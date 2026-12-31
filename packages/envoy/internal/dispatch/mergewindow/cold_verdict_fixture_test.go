package mergewindow_test

import (
	"bytes"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	coldVerdictFixture        = "mergewindow_cold_verdict"
	coldVerdictFixtureEnv     = "DISPATCH_TEST_COLD_VERDICT_FIXTURE"
	coldVerdictBuildSocketEnv = "MERGEWINDOW_COLD_VERDICT_BUILD_SOCKET"
	coldVerdictDumpEnv        = "MERGEWINDOW_COLD_VERDICT_PG_DUMP"
)

func buildColdVerdictFixture(t *testing.T, socket string) {
	t.Helper()
	storetest.BuildBazelFixture(t, socket, coldVerdictFixture, func(database *store.Store) {
		fillColdVerdictFixture(t, database)
		tag, err := database.Pool.Exec(t.Context(), `update pull_request_window_facts
			set draft = true where repo = $1 and number = 350 and draft is distinct from true`, mergewindowtest.Repo)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("plant the archived draft flag: affected %d rows: %v", tag.RowsAffected(), err)
		}
	})
}

func checkColdVerdictFixture(t *testing.T, pgDump string) {
	archived := storetest.OpenBazelFixture(t, coldVerdictFixture)
	fresh := storetest.Open(t)
	fillColdVerdictFixture(t, fresh)
	got, want := dumpColdVerdictFixture(t, pgDump, archived), dumpColdVerdictFixture(t, pgDump, fresh)
	if got != want {
		gotLines, wantLines := strings.Split(got, "\n"), strings.Split(want, "\n")
		for i, line := range gotLines[:min(len(gotLines), len(wantLines))] {
			if line != wantLines[i] {
				t.Fatalf("cold verdict fixture differs from fresh serial intake at dump line %d: archived %.500q, fresh %.500q", i+1, line, wantLines[i])
			}
		}
		t.Fatalf("cold verdict fixture differs from fresh serial intake: archived dump has %d lines, fresh dump has %d", len(gotLines), len(wantLines))
	}
	t.Logf("matched %d bytes of schema, rows and sequence values against fresh serial intake", len(got))
}

func dumpColdVerdictFixture(t *testing.T, pgDump string, database *store.Store) string {
	t.Helper()
	conn := database.Pool.Config().ConnConfig
	cmd := exec.CommandContext(t.Context(), pgDump, "--restrict-key=coldverdict",
		"--host", conn.Host, "--port", strconv.Itoa(int(conn.Port)), "--username", conn.User, "--dbname", conn.Database)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("pg_dump %s: %v: %s", conn.Database, err, stderr.Bytes())
	}
	return string(output)
}

func fillColdVerdictFixture(t *testing.T, database *store.Store) {
	t.Helper()
	at, err := storetest.BazelTemplateTime()
	if err != nil {
		t.Fatal(err)
	}
	var databaseTime time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&databaseTime); err != nil {
		t.Fatal(err)
	}
	if !databaseTime.Equal(at) {
		t.Fatalf("cold verdict fixture needs PostgreSQL's clock at %s, got %s", at, databaseTime)
	}
	h := mergewindowtest.NewHarness(t, database)
	h.SetIntakeTime(at)
	numbers := verdictTimeNumbers()
	seedVerdictTimeIssues(h, numbers, true)
	openVerdictTimePullRequests(t, h, numbers, verdictTimeHeads(numbers), 1, func() time.Time { return at })
}
