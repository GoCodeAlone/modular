package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/GoCodeAlone/modular/dbobserve"
	_ "modernc.org/sqlite"
)

func TestQueryObserverActualSQLite(t *testing.T) {
	service, err := NewDatabaseService(ConnectionConfig{Driver: "sqlite", DSN: ":memory:"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.Close(); err != nil {
			t.Error(err)
		}
	})
	service.DB().SetMaxOpenConns(1)
	observer, err := dbobserve.NewQueryObserver(2, 3)
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := dbobserve.WithQueryObserver(t.Context(), observer, 0)
	if err != nil {
		t.Fatal(err)
	}
	readCtx, err := dbobserve.WithQueryObserver(ctx, observer, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ExecContext(ctx, "CREATE TABLE fixture (value TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ExecuteContext(ctx, "INSERT INTO fixture VALUES (?)", "private-argument-canary"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ExecContext(ctx, "INSERT INTO private_sql_canary VALUES (1)"); err == nil {
		t.Fatal("missing table must fail")
	}
	rows, err := service.QueryContext(readCtx, "SELECT value FROM fixture")
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatal("expected actual row")
	}
	var unsupported int
	if err := rows.Scan(&unsupported); err == nil {
		t.Fatal("expected actual Scan error after successful open")
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	// Raw transactions/row scans require explicit caller-owned boundaries.
	tx, err := service.BeginTx(readCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	finish := dbobserve.BeginQueryObservation(readCtx, dbobserve.QueryComplete)
	if finish == nil {
		t.Fatal("explicit observer absent")
	}
	err = tx.QueryRowContext(readCtx, "SELECT value FROM fixture WHERE 0").Scan(&unsupported)
	finish(err)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("expected actual no rows")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := service.ExecContext(cancelled, "SELECT 1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled SQL returned %v", err)
	}
	expired, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer stop()
	if _, err := service.ExecContext(expired, "SELECT 1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired SQL returned %v", err)
	}
	disabled, err := dbobserve.WithQueryObserver(ctx, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ExecContext(disabled, "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	got := observer.Snapshot()
	if got.Started != 7 || got.Completed != 7 || got.EventsDropped != 4 || len(got.Events) != 3 {
		t.Fatalf("unexpected observation coverage: started=%d completed=%d events=%d dropped=%d", got.Started, got.Completed, len(got.Events), got.EventsDropped)
	}
	if got.Stats[0][dbobserve.QueryExec][dbobserve.QueryOK].Count != 2 ||
		got.Stats[0][dbobserve.QueryExec][dbobserve.QueryError].Count != 1 ||
		got.Stats[0][dbobserve.QueryExec][dbobserve.QueryCanceled].Count != 1 ||
		got.Stats[0][dbobserve.QueryExec][dbobserve.QueryDeadline].Count != 1 ||
		got.Stats[1][dbobserve.QueryOpen][dbobserve.QueryOK].Count != 1 ||
		got.Stats[1][dbobserve.QueryComplete][dbobserve.QueryNoRows].Count != 1 ||
		got.Stats[1][dbobserve.QueryComplete][dbobserve.QueryOK].Count != 0 {
		t.Fatal("incorrect operation, stage, or outcome attribution")
	}
	for i, event := range got.Events {
		if event.Sequence != uint64(i+1) || event.Operation != 0 || event.Stage != dbobserve.QueryExec || event.Duration < 0 {
			t.Fatal("event attribution mismatch")
		}
	}
	raw, err := json.Marshal(got)
	if err != nil || strings.Contains(string(raw), "private-") || strings.Contains(string(raw), "private_sql") || strings.Contains(string(raw), "INSERT") {
		t.Fatal("query diagnostics disclosed raw content")
	}
}
