package legionsession

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestHarnessReaderRejectsCredentialAccess(t *testing.T) {
	h := newHarnessRig(t, "http://127.0.0.1:1", "")
	if reader, err := OpenReader(h.ctx, ""); reader != nil || err != nil {
		t.Fatalf("disabled reader opened a connection: %v", err)
	}
	login := "c4_reader_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	role := pgx.Identifier{login}.Sanitize()
	if _, err := h.db.Exec(h.ctx, "create role "+role+" login password 'fixture-reader-only'; grant agentsession_reader to "+role); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = h.db.Exec(ctx, "revoke select (servers) on session_mcp_servers from "+role)
		if _, err := h.db.Exec(ctx, "drop role "+role); err != nil {
			t.Error(err)
		}
	})
	cfg := h.db.Config()
	file := h.file("reader-dsn", fmt.Sprintf("host=%s port=%d dbname=%s user=%s password=fixture-reader-only sslmode=disable",
		cfg.Host, cfg.Port, cfg.Database, login))
	if _, err := h.db.Exec(h.ctx, "grant select (servers) on session_mcp_servers to "+role); err != nil {
		t.Fatal(err)
	}
	bad, err := OpenReader(h.ctx, file)
	if bad != nil {
		bad.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "least-privilege harness reader") {
		t.Fatalf("the otherwise valid reader with MCP credential access was not refused: %v", err)
	}
	if _, err := h.db.Exec(h.ctx, "revoke select (servers) on session_mcp_servers from "+role); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReader(h.ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var user, readOnly string
	if err := reader.QueryRow(h.ctx, "select current_user, current_setting('default_transaction_read_only')").Scan(&user, &readOnly); err != nil || user != login || readOnly != "on" {
		t.Fatalf("reader login = %s, read only = %s, %v", user, readOnly, err)
	}
	_, err = reader.Exec(h.ctx, "select servers from session_mcp_servers limit 0")
	var refusal interface{ SQLState() string }
	if !errors.As(err, &refusal) || refusal.SQLState() != "42501" {
		t.Fatalf("expected permission refusal for MCP credentials, got %v", err)
	}
	reader.Close()
	if err := reader.Ping(h.ctx); err == nil {
		t.Fatal("closed reader still accepts work")
	}
}
