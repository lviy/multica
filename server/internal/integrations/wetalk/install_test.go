package wetalk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type fakeTx struct{ pgx.Tx }

func (fakeTx) Rollback(context.Context) error { return nil }
func (fakeTx) Commit(context.Context) error   { return nil }

type fakeTxStarter struct{}

func (fakeTxStarter) Begin(context.Context) (pgx.Tx, error) { return fakeTx{}, nil }

type fakeSupervisorNotifier struct {
	calls atomic.Int32
}

func (f *fakeSupervisorNotifier) Notify() { f.calls.Add(1) }

type fakeInstallQueries struct {
	upserted      db.ChannelInstallation
	upsertErr     error
	ownerRow      db.GetChannelInstallationOwnerByAppIDRow
	ownerErr      error
	listRows      []db.ChannelInstallation
	getRow        db.ChannelInstallation
	getErr        error
	revokedStatus string
}

func (f *fakeInstallQueries) WithTx(pgx.Tx) installQueries { return f }

func (f *fakeInstallQueries) ReclaimDeadChannelInstallationByAppID(context.Context, db.ReclaimDeadChannelInstallationByAppIDParams) (pgtype.UUID, error) {
	return pgtype.UUID{}, pgx.ErrNoRows
}

func (f *fakeInstallQueries) UpsertChannelInstallation(_ context.Context, arg db.UpsertChannelInstallationParams) (db.ChannelInstallation, error) {
	if f.upsertErr != nil {
		return db.ChannelInstallation{}, f.upsertErr
	}
	f.upserted = db.ChannelInstallation{
		ID:              util.MustParseUUID("22222222-2222-4222-8222-222222222222"),
		WorkspaceID:     arg.WorkspaceID,
		AgentID:         arg.AgentID,
		ChannelType:     arg.ChannelType,
		Config:          arg.Config,
		Status:          "active",
		InstallerUserID: arg.InstallerUserID,
	}
	return f.upserted, nil
}

func (f *fakeInstallQueries) GetChannelInstallationOwnerByAppID(context.Context, db.GetChannelInstallationOwnerByAppIDParams) (db.GetChannelInstallationOwnerByAppIDRow, error) {
	return f.ownerRow, f.ownerErr
}

func (f *fakeInstallQueries) ListChannelInstallationsByWorkspace(context.Context, db.ListChannelInstallationsByWorkspaceParams) ([]db.ChannelInstallation, error) {
	return f.listRows, nil
}

func (f *fakeInstallQueries) GetChannelInstallationInWorkspace(context.Context, db.GetChannelInstallationInWorkspaceParams) (db.ChannelInstallation, error) {
	if f.getErr != nil {
		return db.ChannelInstallation{}, f.getErr
	}
	return f.getRow, nil
}

func (f *fakeInstallQueries) SetChannelInstallationStatus(_ context.Context, arg db.SetChannelInstallationStatusParams) error {
	f.revokedStatus = arg.Status
	return nil
}

func TestInstallServiceRegisterDefaultsAllowlistAndNotifies(t *testing.T) {
	box := newConfigTestBox(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/auth/session" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"vid":"2199025088954","user":{"engName":"xeryliu","name":"刘"}}`)
	}))
	defer server.Close()

	q := &fakeInstallQueries{}
	notifier := &fakeSupervisorNotifier{}
	svc, err := newInstallService(q, fakeTxStarter{}, box, notifier, server.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}

	wsID := util.MustParseUUID("11111111-1111-4111-8111-111111111111")
	agentID := util.MustParseUUID("33333333-3333-4333-8333-333333333333")
	userID := util.MustParseUUID("55555555-5555-4555-8555-555555555555")

	inst, err := svc.Register(context.Background(), RegisterParams{
		WorkspaceID: wsID,
		AgentID:     agentID,
		InitiatorID: userID,
		AppID:       "a_knot_b8b40eb670",
		ServerURL:   server.URL,
		APIKey:      "oden_ak_live",
		BotName:     "丑橘",
		ProjectIDs:  []string{"proj-1"},
		ReplyBack:   true,
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if notifier.calls.Load() != 1 {
		t.Fatalf("notifier calls = %d, want 1", notifier.calls.Load())
	}
	creds, err := DecodeCredentials(inst.Config, box)
	if err != nil {
		t.Fatalf("DecodeCredentials: %v", err)
	}
	if creds.APIKey != "oden_ak_live" {
		t.Fatalf("decrypted APIKey = %q", creds.APIKey)
	}
	if len(creds.AllowedSenderVIDs) != 1 || creds.AllowedSenderVIDs[0] != "2199025088954" {
		t.Fatalf("AllowedSenderVIDs = %v, want defaulted [2199025088954]", creds.AllowedSenderVIDs)
	}

	// Revoke must update status and notify Supervisor.
	if err := svc.Revoke(context.Background(), inst.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if q.revokedStatus != "revoked" || notifier.calls.Load() != 2 {
		t.Fatalf("revokedStatus=%q calls=%d", q.revokedStatus, notifier.calls.Load())
	}

	// GetInWorkspace NotFound mapping.
	q.getErr = pgx.ErrNoRows
	if _, err := svc.GetInWorkspace(context.Background(), inst.ID, wsID); !errors.Is(err, ErrInstallationNotFound) {
		t.Fatalf("GetInWorkspace err = %v, want ErrInstallationNotFound", err)
	}
}

func TestInstallServiceErrorClassification(t *testing.T) {
	box := newConfigTestBox(t)
	wsID := util.MustParseUUID("11111111-1111-4111-8111-111111111111")
	otherWS := util.MustParseUUID("99999999-9999-4999-8999-999999999999")

	// 1. Auth rejected -> ErrCredentialsRejected.
	authServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer authServer.Close()

	svc, err := newInstallService(&fakeInstallQueries{}, fakeTxStarter{}, box, nil, authServer.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Register(context.Background(), RegisterParams{
		WorkspaceID: wsID, AppID: "bot", ServerURL: authServer.URL, APIKey: "bad", ProjectIDs: []string{"p1"},
	})
	if !errors.Is(err, ErrCredentialsRejected) {
		t.Fatalf("err = %v, want ErrCredentialsRejected", err)
	}

	// 2. Invalid config rejected before dialing.
	_, err = svc.Register(context.Background(), RegisterParams{
		WorkspaceID: wsID, AppID: "", ServerURL: authServer.URL, APIKey: "k", ProjectIDs: []string{"p1"},
	})
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig", err)
	}

	// 3. Unique violation classifies owner conflict.
	okServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"vid":"2199025088954"}`)
	}))
	defer okServer.Close()

	q := &fakeInstallQueries{
		upsertErr: &pgconn.PgError{Code: pgUniqueViolation},
		ownerRow:  db.GetChannelInstallationOwnerByAppIDRow{WorkspaceID: otherWS},
	}
	conflictSvc, err := newInstallService(q, fakeTxStarter{}, box, nil, okServer.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conflictSvc.Register(context.Background(), RegisterParams{
		WorkspaceID: wsID, AppID: "bot", ServerURL: okServer.URL, APIKey: "k", ProjectIDs: []string{"p1"},
	})
	if !errors.Is(err, ErrBotOwnedByAnotherWorkspace) {
		t.Fatalf("err = %v, want ErrBotOwnedByAnotherWorkspace", err)
	}
}
