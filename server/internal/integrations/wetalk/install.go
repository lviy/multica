package wetalk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/integrations/channel/engine"
	"github.com/multica-ai/multica/server/internal/util/secretbox"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var (
	// ErrInstallationNotFound signals no matching WeTalk installation in the workspace.
	ErrInstallationNotFound = errors.New("wetalk installation not found")
	// ErrInvalidConfig signals a client-side validation error (mapped to HTTP 400).
	ErrInvalidConfig = errors.New("wetalk: invalid configuration")
	// ErrCredentialsRejected means WeTalk rejected the supplied API key (HTTP 400).
	ErrCredentialsRejected = errors.New("wetalk: API key rejected by WeTalk")
	// ErrCredentialsUnverifiable means Multica could not reach WeTalk to verify
	// the API key; nothing was persisted (HTTP 503).
	ErrCredentialsUnverifiable = errors.New("wetalk: could not reach WeTalk to verify credentials")
	// ErrBotOwnedByAnotherWorkspace signals the agent_vid is active in another workspace.
	ErrBotOwnedByAnotherWorkspace = errors.New("wetalk: this bot is already connected to a different Multica workspace")
	// ErrBotOwnedBySameWorkspace signals the agent_vid is active on another agent in this workspace.
	ErrBotOwnedBySameWorkspace = errors.New("wetalk: this bot is already connected to another agent in this workspace")
	// ErrBotOwnedByArchivedAgent signals the agent_vid belongs to an archived agent in this workspace.
	ErrBotOwnedByArchivedAgent = errors.New("wetalk: this bot is connected to an archived agent in this workspace")
)

const (
	pgUniqueViolation             = "23505"
	credentialVerificationTimeout = 15 * time.Second
)

// SupervisorNotifier wakes engine.Supervisor for an immediate sweep after an
// installation is created, rotated, or revoked.
type SupervisorNotifier interface {
	Notify()
}

type installQueries interface {
	WithTx(tx pgx.Tx) installQueries
	UpsertChannelInstallation(ctx context.Context, arg db.UpsertChannelInstallationParams) (db.ChannelInstallation, error)
	ReclaimDeadChannelInstallationByAppID(ctx context.Context, arg db.ReclaimDeadChannelInstallationByAppIDParams) (pgtype.UUID, error)
	GetChannelInstallationOwnerByAppID(ctx context.Context, arg db.GetChannelInstallationOwnerByAppIDParams) (db.GetChannelInstallationOwnerByAppIDRow, error)
	ListChannelInstallationsByWorkspace(ctx context.Context, arg db.ListChannelInstallationsByWorkspaceParams) ([]db.ChannelInstallation, error)
	GetChannelInstallationInWorkspace(ctx context.Context, arg db.GetChannelInstallationInWorkspaceParams) (db.ChannelInstallation, error)
	SetChannelInstallationStatus(ctx context.Context, arg db.SetChannelInstallationStatusParams) error
}

type dbInstallQueries struct{ *db.Queries }

func (q dbInstallQueries) WithTx(tx pgx.Tx) installQueries {
	return dbInstallQueries{q.Queries.WithTx(tx)}
}

// InstallService validates WeTalk credentials live via ValidateSession, encrypts
// the API key at rest using secretbox, persists into channel_installation, and
// notifies engine.Supervisor for immediate hot reload.
type InstallService struct {
	box        *secretbox.Box
	q          installQueries
	tx         engine.TxStarter
	httpClient *http.Client
	notifier   SupervisorNotifier
	logger     *slog.Logger
}

// NewInstallService constructs an InstallService backed by PostgreSQL queries.
func NewInstallService(q *db.Queries, tx engine.TxStarter, box *secretbox.Box, notifier SupervisorNotifier, logger *slog.Logger) (*InstallService, error) {
	if q == nil {
		return nil, errors.New("wetalk: InstallService requires queries")
	}
	return newInstallService(dbInstallQueries{q}, tx, box, notifier, nil, logger)
}

func newInstallService(q installQueries, tx engine.TxStarter, box *secretbox.Box, notifier SupervisorNotifier, httpClient *http.Client, logger *slog.Logger) (*InstallService, error) {
	if box == nil {
		return nil, errors.New("wetalk: InstallService requires a non-nil secretbox.Box")
	}
	if q == nil {
		return nil, errors.New("wetalk: InstallService requires queries")
	}
	if tx == nil {
		return nil, errors.New("wetalk: InstallService requires a tx starter")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: credentialVerificationTimeout}
	}
	if logger == nil {
		logger = slog.Default()
	}
	// Guard against typed-nil Supervisor pointers stored in the interface.
	if notifier != nil && isTypedNil(notifier) {
		notifier = nil
	}
	return &InstallService{
		box:        box,
		q:          q,
		tx:         tx,
		httpClient: httpClient,
		notifier:   notifier,
		logger:     logger,
	}, nil
}

// RegisterParams carries the inputs to register or update a WeTalk whiteboard bot.
type RegisterParams struct {
	WorkspaceID       pgtype.UUID
	AgentID           pgtype.UUID
	InitiatorID       pgtype.UUID
	AppID             string
	ServerURL         string
	APIKey            string
	BotName           string
	ProjectIDs        []string
	DocIDs            []string
	AllowedSenderVIDs []string
	ReplyBack         bool
}

// Register verifies the WeTalk API key live via ValidateSession, defaults
// AllowedSenderVIDs to the authenticated user's VID if omitted, encrypts the
// key at rest, upserts channel_installation, and wakes engine.Supervisor.
func (s *InstallService) Register(ctx context.Context, p RegisterParams) (db.ChannelInstallation, error) {
	cfg := normalizeConfig(InstallConfig{
		AppID:             p.AppID,
		ServerURL:         p.ServerURL,
		BotName:           p.BotName,
		ProjectIDs:        p.ProjectIDs,
		DocIDs:            p.DocIDs,
		AllowedSenderVIDs: p.AllowedSenderVIDs,
		ReplyBack:         p.ReplyBack,
	})
	apiKey := strings.TrimSpace(p.APIKey)

	if err := prevalidateRegisterInputs(cfg, apiKey); err != nil {
		return db.ChannelInstallation{}, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}

	client := NewClient(cfg.ServerURL, apiKey, s.httpClient)
	sess, err := client.ValidateSession(ctx)
	if err != nil {
		if errors.Is(err, ErrAuthRejected) {
			return db.ChannelInstallation{}, fmt.Errorf("%w: %v", ErrCredentialsRejected, err)
		}
		return db.ChannelInstallation{}, fmt.Errorf("%w: %v", ErrCredentialsUnverifiable, err)
	}

	// Default allowlist to the authenticated API-key owner so a deployment is
	// fail-closed even when the caller omits allowed_sender_vids.
	if len(cfg.AllowedSenderVIDs) == 0 && strings.TrimSpace(sess.ID) != "" {
		cfg.AllowedSenderVIDs = []string{strings.TrimSpace(sess.ID)}
	}

	cfgJSON, err := EncodeConfig(cfg, apiKey, s.box)
	if err != nil {
		return db.ChannelInstallation{}, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}

	inst, err := s.persistInstall(ctx, p.WorkspaceID, p.AgentID, p.InitiatorID, cfg.AppID, cfgJSON)
	if err != nil {
		return db.ChannelInstallation{}, err
	}
	s.notifySupervisor()
	return inst, nil
}

func prevalidateRegisterInputs(cfg InstallConfig, apiKey string) error {
	switch {
	case cfg.AppID == "":
		return errors.New("app_id is required")
	case apiKey == "":
		return errors.New("api_key is required")
	case len(cfg.ProjectIDs) == 0 && len(cfg.DocIDs) == 0:
		return errors.New("project_ids or doc_ids is required")
	case len(cfg.DocIDs) > maxSubscriptionDocIDs:
		return fmt.Errorf("doc_ids exceeds the %d-item limit", maxSubscriptionDocIDs)
	case containsBlank(cfg.ProjectIDs) || containsBlank(cfg.DocIDs):
		return errors.New("project_ids and doc_ids cannot contain blank IDs")
	case containsBlank(cfg.AllowedSenderVIDs):
		return errors.New("allowed_sender_vids cannot contain blank VIDs")
	}
	u, err := url.Parse(cfg.ServerURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("server_url must be an absolute http/https URL")
	}
	return nil
}

func (s *InstallService) persistInstall(ctx context.Context, wsID, agentID, installerID pgtype.UUID, appID string, configJSON []byte) (db.ChannelInstallation, error) {
	tx, err := s.tx.Begin(ctx)
	if err != nil {
		return db.ChannelInstallation{}, fmt.Errorf("begin wetalk install tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	qtx := s.q.WithTx(tx)

	if _, err := qtx.ReclaimDeadChannelInstallationByAppID(ctx, db.ReclaimDeadChannelInstallationByAppIDParams{
		ChannelType: string(TypeWeTalk),
		AppID:       appID,
		WorkspaceID: wsID,
		AgentID:     agentID,
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return db.ChannelInstallation{}, fmt.Errorf("reclaim dead wetalk installation: %w", err)
	}

	inst, err := qtx.UpsertChannelInstallation(ctx, db.UpsertChannelInstallationParams{
		WorkspaceID:     wsID,
		AgentID:         agentID,
		ChannelType:     string(TypeWeTalk),
		Config:          configJSON,
		InstallerUserID: installerID,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
			return db.ChannelInstallation{}, s.liveOwnerConflictErr(ctx, wsID, appID)
		}
		return db.ChannelInstallation{}, fmt.Errorf("upsert wetalk installation: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return db.ChannelInstallation{}, fmt.Errorf("commit wetalk install: %w", err)
	}
	return inst, nil
}

func (s *InstallService) liveOwnerConflictErr(ctx context.Context, requestingWorkspaceID pgtype.UUID, appID string) error {
	owner, err := s.q.GetChannelInstallationOwnerByAppID(ctx, db.GetChannelInstallationOwnerByAppIDParams{
		ChannelType: string(TypeWeTalk),
		AppID:       appID,
	})
	if err != nil {
		return ErrBotOwnedByAnotherWorkspace
	}
	switch {
	case owner.WorkspaceID != requestingWorkspaceID:
		return ErrBotOwnedByAnotherWorkspace
	case owner.AgentArchivedAt.Valid:
		return ErrBotOwnedByArchivedAgent
	default:
		return ErrBotOwnedBySameWorkspace
	}
}

// ListByWorkspace lists all WeTalk installations in the given workspace.
func (s *InstallService) ListByWorkspace(ctx context.Context, wsID pgtype.UUID) ([]db.ChannelInstallation, error) {
	return s.q.ListChannelInstallationsByWorkspace(ctx, db.ListChannelInstallationsByWorkspaceParams{
		WorkspaceID: wsID,
		ChannelType: string(TypeWeTalk),
	})
}

// GetInWorkspace looks up a WeTalk installation scoped to wsID.
func (s *InstallService) GetInWorkspace(ctx context.Context, id, wsID pgtype.UUID) (db.ChannelInstallation, error) {
	inst, err := s.q.GetChannelInstallationInWorkspace(ctx, db.GetChannelInstallationInWorkspaceParams{
		ID:          id,
		WorkspaceID: wsID,
		ChannelType: string(TypeWeTalk),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.ChannelInstallation{}, ErrInstallationNotFound
		}
		return db.ChannelInstallation{}, err
	}
	return inst, nil
}

// Revoke flips status to 'revoked' and notifies engine.Supervisor so the active
// SSE connection tears down immediately.
func (s *InstallService) Revoke(ctx context.Context, id pgtype.UUID) error {
	if err := s.q.SetChannelInstallationStatus(ctx, db.SetChannelInstallationStatusParams{
		ID:     id,
		Status: "revoked",
	}); err != nil {
		return err
	}
	s.notifySupervisor()
	return nil
}

func (s *InstallService) notifySupervisor() {
	if s.notifier != nil {
		s.notifier.Notify()
	}
}

func isTypedNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func:
		return rv.IsNil()
	default:
		return false
	}
}
