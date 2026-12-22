package ledger

import (
	"context"
	"database/sql"
	"net/url"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/stelfin/stelfin/ledger/migrations"
)

// Every Down has to undo its Up, and nothing else ever runs one: a broken one
// is otherwise found on the day a deployment needs to roll back.
func TestEveryMigrationRollsBackAndReapplies(t *testing.T) {
	ctx := context.Background()
	// A database of its own, so the tests sharing the other are not disturbed.
	if _, err := testPool.Exec(ctx, "CREATE DATABASE rollback_test"); err != nil {
		t.Fatalf("create database: %v", err)
	}
	dsn, err := url.Parse(testPool.Config().ConnString())
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	dsn.Path = "/rollback_test"

	if err := Migrate(dsn.String()); err != nil {
		t.Fatalf("apply: %v", err)
	}
	db, err := sql.Open("pgx", dsn.String())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	goose.SetBaseFS(migrations.FS)

	version := func() int64 {
		t.Helper()
		v, err := goose.GetDBVersion(db)
		if err != nil {
			t.Fatalf("version: %v", err)
		}
		return v
	}
	top := version()

	for v := top; v > 0; v = version() {
		if err := goose.Down(db, "."); err != nil {
			t.Fatalf("roll back %d: %v", v, err)
		}
		if err := db.PingContext(ctx); err != nil {
			t.Fatalf("database after rolling back %d: %v", v, err)
		}
	}

	// goose's own version table is the one thing that stays.
	for what, query := range map[string]string{
		"table": `SELECT tablename FROM pg_tables
		           WHERE schemaname = 'public' AND tablename <> 'goose_db_version'`,
		"function": `SELECT p.proname FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		              WHERE n.nspname = 'public'`,
		"trigger": `SELECT t.tgname FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
		             JOIN pg_namespace n ON n.oid = c.relnamespace
		             WHERE n.nspname = 'public' AND NOT t.tgisinternal`,
	} {
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			t.Fatalf("list %ss: %v", what, err)
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatalf("scan: %v", err)
			}
			t.Errorf("%s %s is left after a full rollback", what, name)
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
	}

	if err := goose.Up(db, "."); err != nil {
		t.Fatalf("apply again: %v", err)
	}
	if got := version(); got != top {
		t.Errorf("version after reapplying = %d, want %d", got, top)
	}
}
