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
	// StreamIdleTimeout bounds how long an SSE stream may go without receiving
	// any line or heartbeat comment before being torn down for reconnect.
	// Zero uses defaultStreamIdleTimeout (90s).
	StreamIdleTimeout time.Duration
	Logger            *slog.Logger
}

// RegisterWeTalk registers the WeTalk channel Factory on reg so engine.Supervisor
// manages leases, hot reloads, and reconnect backoff per active installation.
func RegisterWeTalk(reg *channel.Registry, deps ChannelDeps) {
	reg.Register(typeWeTalk, newWeTalkFactory(deps))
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
	idleTimeout := deps.StreamIdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = defaultStreamIdleTimeout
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
		creds, err := decodeCredentials(cfg.Raw, deps.Box)
		if err != nil {
			return nil, err
		}
		streamClient := newClient(creds.ServerURL, creds.APIKey, streamHTTP)
		streamClient.streamIdleTimeout = idleTimeout
		return &wetalkChannel{
			installationID: cfg.ID,
			creds:          creds,
			apiClient:      newClient(creds.ServerURL, creds.APIKey, apiHTTP),
			streamClient:   streamClient,
			inbound:        deps.Inbound,
			lastSeen:       tracker,
			logger:         logger,
		}, nil
	}
}

type wetalkChannel struct {
	installationID pgtype.UUID
	creds          credentials
	apiClient      *client
	streamClient   *client
	inbound        *InboundProcessor
	lastSeen       *lastSeenTracker
	logger         *slog.Logger
}

func (c *wetalkChannel) Type() channel.Type { return typeWeTalk }

func (c *wetalkChannel) Capabilities() channel.Capability { return channel.CapText }

func (c *wetalkChannel) Disconnect(context.Context) error { return nil }

func (c *wetalkChannel) Send(ctx context.Context, out channel.OutboundMessage) (channel.SendResult, error) {
	res, err := c.apiClient.pushWhiteboardMessage(ctx, whiteboardPushRequest{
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
// Once a stream receives its "subscribed" control frame, Connect triggers a
// single catch-up pass for tracked discussions (closing any gap between
// disconnect and re-subscribe; persistent dedup absorbs overlap).
//
// Global auth rejection (errAuthRejected / HTTP 401) cancels all sibling
// streams and parks on <-ctx.Done() so engine.Supervisor does not spin in a
// reconnect storm. Single-target 403 (errTargetForbidden) logs a warning and
// isolates only that target; Connect parks only if every target is forbidden.
func (c *wetalkChannel) Connect(ctx context.Context) error {
	targets := c.subscribeTargets()
	if len(targets) == 0 {
		return errors.New("wetalk: no subscribe targets configured")
	}

	// Capture existing lastSeen snapshot BEFORE seeding new discussions so a
	// fresh cold start does not unnecessarily backfill historical messages,
	// while a subsequent disconnect will backfill configured DocIDs and bound
	// discussions from the time Connect first ran.
	hadTracked := c.lastSeen.Snapshot(c.installationID)
	c.seedInitialDiscussions(ctx, time.Now().UnixMilli())

	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()

	type targetOutcome struct {
		err       error
		forbidden bool
		authFail  bool
	}
	outcomes := make(chan targetOutcome, len(targets))
	var wg sync.WaitGroup
	var catchUpOnce sync.Once
	triggerCatchUp := func() {
		if len(hadTracked) == 0 {
			return
		}
		catchUpOnce.Do(func() {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c.catchUp(streamCtx)
			}()
		})
	}

	for _, target := range targets {
		target := target
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := c.streamClient.subscribeEvents(streamCtx, target, triggerCatchUp, func(ev sseEvent) error {
				if ev.Kind != "message" {
					return nil
				}
				if err := c.inbound.handleMessage(streamCtx, c.installationID, c.creds, c.apiClient, ev.discussionMessage); err != nil {
					return err
				}
				c.lastSeen.Update(c.installationID, ev.DocID, ev.Timestamp)
				return nil
			})
			if err == nil && streamCtx.Err() == nil {
				err = errors.New("wetalk: SSE stream closed by server")
			}
			if errors.Is(err, errTargetForbidden) {
				c.logger.WarnContext(ctx, "wetalk: SSE target forbidden; isolating target while keeping remaining streams active",
					"installation_id", util.UUIDToString(c.installationID),
					"project_id", target.ProjectID,
					"doc_count", len(target.DocIDs),
					"error", err)
				outcomes <- targetOutcome{err: err, forbidden: true}
				return
			}
			outcomes <- targetOutcome{
				err:      err,
				authFail: errors.Is(err, errAuthRejected),
			}
			streamCancel()
		}()
	}

	wg.Wait()
	close(outcomes)

	if ctx.Err() != nil {
		return nil
	}

	var firstErr error
	authRejected := false
	forbiddenCount := 0
	for o := range outcomes {
		if o.err == nil {
			continue
		}
		if firstErr == nil {
			firstErr = o.err
		}
		if o.authFail {
			authRejected = true
		}
		if o.forbidden {
			forbiddenCount++
		}
	}

	if authRejected || forbiddenCount == len(targets) {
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

func (c *wetalkChannel) seedInitialDiscussions(ctx context.Context, nowMs int64) {
	for _, docID := range c.creds.DocIDs {
		c.lastSeen.SeedIfAbsent(c.installationID, docID, nowMs)
	}
	for _, docID := range c.inbound.listBoundDiscussions(ctx, c.installationID) {
		c.lastSeen.SeedIfAbsent(c.installationID, docID, nowMs)
	}
}

func (c *wetalkChannel) subscribeTargets() []subscribeTarget {
	targets := make([]subscribeTarget, 0, len(c.creds.ProjectIDs)+1)
	for _, pid := range c.creds.ProjectIDs {
		targets = append(targets, subscribeTarget{ProjectID: pid})
	}
	if len(c.creds.DocIDs) > 0 {
		targets = append(targets, subscribeTarget{DocIDs: c.creds.DocIDs})
	}
	return targets
}

// catchUp backfills messages since the last observed timestamp for discussions
// tracked on this installation. Duplicate messages are absorbed by persistent
// messageId dedup in InboundProcessor. On any message handling failure, cursor
// advancement halts for that discussion so the failed message is retried on the
// next reconnect rather than skipped.
func (c *wetalkChannel) catchUp(ctx context.Context) {
	snapshot := c.lastSeen.Snapshot(c.installationID)
	for docID, sinceMs := range snapshot {
		if ctx.Err() != nil {
			return
		}
		msgs, err := c.apiClient.fetchMessagesSince(ctx, docID, sinceMs)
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
			if err := c.inbound.handleMessage(ctx, c.installationID, c.creds, c.apiClient, m); err != nil {
				c.logger.WarnContext(ctx, "wetalk: catch-up message handling failed; halting cursor advance for discussion",
					"installation_id", util.UUIDToString(c.installationID),
					"doc_id", m.DocID,
					"message_id", m.MessageID,
					"error", err)
				break
			}
			c.lastSeen.Update(c.installationID, m.DocID, m.Timestamp)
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

func (t *lastSeenTracker) SeedIfAbsent(installationID pgtype.UUID, docID string, tsMs int64) {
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
	if _, exists := byDoc[docID]; !exists {
		byDoc[docID] = tsMs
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
