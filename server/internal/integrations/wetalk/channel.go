package wetalk

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/integrations/channel"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/internal/util/secretbox"
)

const defaultAPITimeout = 15 * time.Second

// ChannelDeps are the shared dependencies closed over by the WeTalk channel
// Factory registered into channel.Registry.
type ChannelDeps struct {
	Box     *secretbox.Box
	Inbound *InboundProcessor
	// HTTPClient is used for bounded REST requests (catch-up, whiteboard-push).
	// Nil defaults to a client with defaultAPITimeout.
	HTTPClient *http.Client
	// StreamHTTPClient is used for long-lived SSE streams and MUST NOT set a
	// short total Timeout. Nil defaults to &http.Client{Timeout: 0}.
	StreamHTTPClient *http.Client
	Logger           *slog.Logger
}

// RegisterWeTalk registers the WeTalk channel Factory on reg so engine.Supervisor
// manages leases, hot reloads, and reconnect backoff per active installation.
func RegisterWeTalk(reg *channel.Registry, deps ChannelDeps) {
	reg.Register(TypeWeTalk, newWeTalkFactory(deps))
}

func newWeTalkFactory(deps ChannelDeps) channel.Factory {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	apiHTTP := deps.HTTPClient
	if apiHTTP == nil {
		apiHTTP = &http.Client{Timeout: defaultAPITimeout}
	}
	streamHTTP := deps.StreamHTTPClient
	if streamHTTP == nil {
		streamHTTP = &http.Client{}
	}
	// Shared across Supervisor reconnects so lastSeenMs survives channel rebuilds.
	tracker := newLastSeenTracker()

	return func(cfg channel.Config) (channel.Channel, error) {
		if deps.Box == nil {
			return nil, errors.New("wetalk: secretbox is required")
		}
		if deps.Inbound == nil {
			return nil, errors.New("wetalk: inbound processor is required")
		}
		creds, err := DecodeCredentials(cfg.Raw, deps.Box)
		if err != nil {
			return nil, err
		}
		return &wetalkChannel{
			installationID: cfg.ID,
			creds:          creds,
			apiClient:      NewClient(creds.ServerURL, creds.APIKey, apiHTTP),
			streamClient:   NewClient(creds.ServerURL, creds.APIKey, streamHTTP),
			inbound:        deps.Inbound,
			lastSeen:       tracker,
			logger:         logger,
		}, nil
	}
}

type wetalkChannel struct {
	installationID pgtype.UUID
	creds          Credentials
	apiClient      *Client
	streamClient   *Client
	inbound        *InboundProcessor
	lastSeen       *lastSeenTracker
	logger         *slog.Logger
}

func (c *wetalkChannel) Type() channel.Type { return TypeWeTalk }

func (c *wetalkChannel) Capabilities() channel.Capability { return channel.CapText }

func (c *wetalkChannel) Disconnect(context.Context) error { return nil }

func (c *wetalkChannel) Send(ctx context.Context, out channel.OutboundMessage) (channel.SendResult, error) {
	res, err := c.apiClient.PushWhiteboardMessage(ctx, WhiteboardPushRequest{
		AgentVID: c.creds.AppID,
		DocID:    out.ChatID,
		Content:  out.Text,
	})
	if err != nil {
		return channel.SendResult{}, err
	}
	c.inbound.RecordBotMessage(c.installationID, res.MessageID)
	return channel.SendResult{MessageID: res.MessageID}, nil
}

// Connect opens parallel SSE streams for all configured projects and docIds.
// Before streaming on a reconnect, it backfills missed messages using tracked
// per-discussion lastSeenMs timestamps. If WeTalk returns ErrAuthRejected (e.g.
// HTTP 200 + JSON 401), Connect parks on <-ctx.Done() rather than returning an
// error so engine.Supervisor does not spin in a reconnect storm until
// credentials rotate or the installation is revoked.
func (c *wetalkChannel) Connect(ctx context.Context) error {
	targets := c.subscribeTargets()
	if len(targets) == 0 {
		return errors.New("wetalk: no subscribe targets configured")
	}

	c.catchUp(ctx)
	if ctx.Err() != nil {
		return nil
	}

	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()

	errCh := make(chan error, len(targets))
	var wg sync.WaitGroup
	for _, target := range targets {
		target := target
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := c.streamClient.SubscribeEvents(streamCtx, target, func(ev SSEEvent) error {
				if ev.Kind != "message" {
					return nil
				}
				c.lastSeen.Update(c.installationID, ev.DocID, ev.Timestamp)
				return c.inbound.handleMessage(streamCtx, c.installationID, c.creds, c.apiClient, ev.DiscussionMessage)
			})
			if err == nil && streamCtx.Err() == nil {
				err = errors.New("wetalk: SSE stream closed by server")
			}
			errCh <- err
			streamCancel()
		}()
	}

	wg.Wait()
	close(errCh)

	if ctx.Err() != nil {
		return nil
	}

	var firstErr error
	authRejected := false
	for err := range errCh {
		if err == nil {
			continue
		}
		if firstErr == nil {
			firstErr = err
		}
		if errors.Is(err, ErrAuthRejected) {
			authRejected = true
		}
	}

	if authRejected {
		c.logger.ErrorContext(ctx, "wetalk: SSE subscription rejected by WeTalk; parking until credentials rotate or installation is revoked",
			"installation_id", util.UUIDToString(c.installationID),
			"app_id", c.creds.AppID,
			"error", firstErr)
		<-ctx.Done()
		return nil
	}
	if firstErr != nil {
		return firstErr
	}
	return errors.New("wetalk: SSE stream exited unexpectedly")
}

func (c *wetalkChannel) subscribeTargets() []SubscribeTarget {
	targets := make([]SubscribeTarget, 0, len(c.creds.ProjectIDs)+1)
	for _, pid := range c.creds.ProjectIDs {
		targets = append(targets, SubscribeTarget{ProjectID: pid})
	}
	if len(c.creds.DocIDs) > 0 {
		targets = append(targets, SubscribeTarget{DocIDs: c.creds.DocIDs})
	}
	return targets
}

// catchUp backfills messages since the last observed timestamp for discussions
// tracked on this installation. Duplicate messages are absorbed by persistent
// messageId dedup in InboundProcessor.
func (c *wetalkChannel) catchUp(ctx context.Context) {
	snapshot := c.lastSeen.Snapshot(c.installationID)
	for docID, sinceMs := range snapshot {
		if ctx.Err() != nil {
			return
		}
		msgs, err := c.apiClient.FetchMessagesSince(ctx, docID, sinceMs)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			c.logger.WarnContext(ctx, "wetalk: reconnect catch-up failed",
				"installation_id", util.UUIDToString(c.installationID),
				"doc_id", docID,
				"since_ms", sinceMs,
				"error", err)
			continue
		}
		for _, m := range msgs {
			if ctx.Err() != nil {
				return
			}
			if m.DocID == "" {
				m.DocID = docID
			}
			c.lastSeen.Update(c.installationID, m.DocID, m.Timestamp)
			if err := c.inbound.handleMessage(ctx, c.installationID, c.creds, c.apiClient, m); err != nil {
				c.logger.WarnContext(ctx, "wetalk: catch-up message handling failed",
					"installation_id", util.UUIDToString(c.installationID),
					"doc_id", m.DocID,
					"message_id", m.MessageID,
					"error", err)
			}
		}
	}
}

type lastSeenTracker struct {
	mu   sync.Mutex
	docs map[string]map[string]int64 // installationID -> docID -> max timestamp ms
}

func newLastSeenTracker() *lastSeenTracker {
	return &lastSeenTracker{
		docs: make(map[string]map[string]int64),
	}
}

func (t *lastSeenTracker) Update(installationID pgtype.UUID, docID string, tsMs int64) {
	if docID == "" || tsMs <= 0 {
		return
	}
	key := util.UUIDToString(installationID)
	t.mu.Lock()
	defer t.mu.Unlock()
	byDoc, ok := t.docs[key]
	if !ok {
		byDoc = make(map[string]int64)
		t.docs[key] = byDoc
	}
	if tsMs > byDoc[docID] {
		byDoc[docID] = tsMs
	}
}

func (t *lastSeenTracker) Snapshot(installationID pgtype.UUID) map[string]int64 {
	key := util.UUIDToString(installationID)
	t.mu.Lock()
	defer t.mu.Unlock()
	byDoc := t.docs[key]
	if len(byDoc) == 0 {
		return nil
	}
	out := make(map[string]int64, len(byDoc))
	for docID, ts := range byDoc {
		out[docID] = ts
	}
	return out
}

// Compile-time check that wetalkChannel satisfies channel.Channel.
var _ channel.Channel = (*wetalkChannel)(nil)
