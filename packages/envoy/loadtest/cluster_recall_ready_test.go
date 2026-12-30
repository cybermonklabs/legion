package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestARecallReadsTheTargetServersReadiness runs the read that a recall's pod waits on
// (cluster/scratch.sh's RECALL_READY_SH) on the target server's schema. That server keeps no record
// of the fill of the search items, since it runs none at boot, so there is none to wait for. A
// server that keeps the record is still waited for.
func TestARecallReadsTheTargetServersReadiness(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile(filepath.Join("cluster", "scratch.sh"))
	if err != nil {
		t.Fatal(err)
	}
	_, read, _ := strings.Cut(string(script), "RECALL_READY_SH <<")
	_, read, _ = strings.Cut(read, "<<'SQL'\n")
	read, _, ended := strings.Cut(read, "\nSQL\n")
	if !ended {
		t.Fatal("cluster/scratch.sh holds no readiness query of a recall")
	}
	conn, err := openFillCompatibilityDatabase(t, "f860341").Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, server := range []struct{ record, want string }{
		{"", "true"},
		{"create table public.search_items_fill (done boolean not null); insert into public.search_items_fill values (true), (false)", "false"},
		{"update public.search_items_fill set done = true", "true"},
	} {
		if _, err := conn.Exec(t.Context(), server.record, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("write the fill's record: %v", err)
		}
		results, err := conn.Conn().PgConn().Exec(t.Context(), read).ReadAll()
		if err != nil {
			t.Fatalf("read the readiness after %q: %v", server.record, err)
		}
		var fill []string
		for _, row := range results[len(results)-1].Rows {
			if string(row[0]) == "fill" {
				fill = append(fill, string(row[1]))
			}
		}
		if len(fill) != 1 || fill[0] != server.want {
			t.Errorf("after %q the fill reads %q, want one %s", server.record, fill, server.want)
		}
	}
}
