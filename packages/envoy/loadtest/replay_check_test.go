package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAReplayScanRunsWithoutTheRolesStatementTimeout(t *testing.T) {
	db := storetest.Open(t)
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	name := db.Pool.Config().ConnConfig.Database
	scan := dbFlags{ef: foreignFlags(), db: &name}
	scan.ef.pg = db.Pool.Config().ConnString()
	conn, err := scan.connect(t.Context())
	if err != nil {
		t.Fatalf("connect to the scanned database: %v", err)
	}
	defer conn.Close(t.Context())
	var limit string
	if err := conn.QueryRow(t.Context(), "show statement_timeout").Scan(&limit); err != nil || limit != "0" {
		t.Errorf("a replay scan runs under statement_timeout %q (%v), want 0", limit, err)
	}
}
