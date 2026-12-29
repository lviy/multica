package migrations

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const wetalkOriginMigrationTestSchema = "wetalk_origin_migration_test"

func TestWeTalkOriginMigrationsUpDownAndCatalog(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("integration test requires Postgres at DATABASE_URL")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect to Postgres: %v", err)
	}
	defer pool.Close()

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire Postgres connection: %v", err)
	}
	defer conn.Release()

	cleanup := func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+wetalkOriginMigrationTestSchema+" CASCADE")
	}
	cleanup()
	t.Cleanup(cleanup)
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+wetalkOriginMigrationTestSchema); err != nil {
		t.Fatalf("create isolated migration schema: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT set_config('search_path', $1, false)`, wetalkOriginMigrationTestSchema); err != nil {
		t.Fatalf("set isolated migration search path: %v", err)
	}

	if _, err := conn.Exec(ctx, `
		CREATE TABLE issue (
			id UUID PRIMARY KEY,
			origin_type TEXT NULL
		);
		ALTER TABLE issue ADD CONSTRAINT issue_origin_type_check
			CHECK (origin_type IN ('autopilot', 'quick_create', 'lark_chat', 'slack_chat', 'agent_create', 'dingtalk_chat', 'wecom_chat', 'telegram_chat', 'weixin_chat'));
	`); err != nil {
		t.Fatalf("create pre-WeTalk issue table: %v", err)
	}

	assertWeTalkOriginRejected(t, ctx, conn.Conn(), "00000000-0000-4000-8000-000000000001")

	applyMigrationFile(t, ctx, conn.Conn(), "1063_issue_origin_wetalk_chat.up.sql")
	assertWeTalkOriginConstraint(t, ctx, conn.Conn(), false, true)
	if _, err := conn.Exec(ctx, `INSERT INTO issue (id, origin_type) VALUES ($1, 'wetalk_chat')`, "00000000-0000-4000-8000-000000000002"); err != nil {
		t.Fatalf("insert wetalk_chat after widening constraint: %v", err)
	}

	applyMigrationFile(t, ctx, conn.Conn(), "1064_issue_origin_wetalk_chat_validate.up.sql")
	assertWeTalkOriginConstraint(t, ctx, conn.Conn(), true, true)

	applyMigrationFile(t, ctx, conn.Conn(), "1064_issue_origin_wetalk_chat_validate.down.sql")
	assertWeTalkOriginConstraint(t, ctx, conn.Conn(), false, true)
	if _, err := conn.Exec(ctx, `DELETE FROM issue WHERE origin_type = 'wetalk_chat'`); err != nil {
		t.Fatalf("remove WeTalk row before narrowing rollback: %v", err)
	}
	applyMigrationFile(t, ctx, conn.Conn(), "1063_issue_origin_wetalk_chat.down.sql")
	assertWeTalkOriginConstraint(t, ctx, conn.Conn(), true, false)
	assertWeTalkOriginRejected(t, ctx, conn.Conn(), "00000000-0000-4000-8000-000000000003")

	// Verify 1065 (table without FKs) and 1066 (single-statement CONCURRENTLY index).
	applyMigrationFile(t, ctx, conn.Conn(), "1065_wetalk_discussion_issue_binding.up.sql")
	var fkCount int
	if err := conn.QueryRow(ctx, `
		SELECT count(*)
		FROM pg_constraint
		WHERE conrelid = 'wetalk_discussion_issue_binding'::regclass AND contype = 'f'
	`).Scan(&fkCount); err != nil {
		t.Fatalf("inspect wetalk_discussion_issue_binding FKs: %v", err)
	}
	if fkCount != 0 {
		t.Fatalf("wetalk_discussion_issue_binding has %d foreign keys, want 0", fkCount)
	}
	applyMigrationFile(t, ctx, conn.Conn(), "1066_wetalk_discussion_issue_binding_issue_idx.up.sql")
	var idxValid bool
	if err := conn.QueryRow(ctx, `
		SELECT indisvalid
		FROM pg_index
		WHERE indexrelid = 'idx_wetalk_discussion_issue_binding_issue_id'::regclass
	`).Scan(&idxValid); err != nil {
		t.Fatalf("inspect concurrent index: %v", err)
	}
	if !idxValid {
		t.Fatal("idx_wetalk_discussion_issue_binding_issue_id is not valid")
	}
	applyMigrationFile(t, ctx, conn.Conn(), "1066_wetalk_discussion_issue_binding_issue_idx.down.sql")
	applyMigrationFile(t, ctx, conn.Conn(), "1065_wetalk_discussion_issue_binding.down.sql")
}

func assertWeTalkOriginConstraint(t *testing.T, ctx context.Context, conn *pgx.Conn, wantValidated, wantWeTalk bool) {
	t.Helper()
	var validated bool
	var definition string
	if err := conn.QueryRow(ctx, `
		SELECT convalidated, pg_get_constraintdef(oid)
		FROM pg_constraint
		WHERE conrelid = 'issue'::regclass AND conname = 'issue_origin_type_check'
	`).Scan(&validated, &definition); err != nil {
		t.Fatalf("inspect issue origin constraint: %v", err)
	}
	if validated != wantValidated {
		t.Fatalf("constraint validated = %t, want %t", validated, wantValidated)
	}
	if strings.Contains(definition, "wetalk_chat") != wantWeTalk {
		t.Fatalf("constraint WeTalk membership = %t, want %t: %s", strings.Contains(definition, "wetalk_chat"), wantWeTalk, definition)
	}
}

func assertWeTalkOriginRejected(t *testing.T, ctx context.Context, conn *pgx.Conn, id string) {
	t.Helper()
	if _, err := conn.Exec(ctx, `INSERT INTO issue (id, origin_type) VALUES ($1, 'wetalk_chat')`, id); !isCheckViolation(err) {
		t.Fatalf("insert wetalk_chat under pre-WeTalk constraint: got %v, want check violation", err)
	}
}
