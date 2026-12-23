package telemetry_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// TestIssueFactsKeepARepairCommentWhole: an `Affected at merge <commit>:` comment reaches
// events.issue_facts whole, so a reader gets the prover issues listed after its first line
// (20261222055928_issue_facts_repair_bodies). A comment that names such a record past its start
// keeps its first line, and a long first line keeps 200 characters, as before. The control is the
// body's DEFAULT as 20261222030000_issue_timeline made it, which keeps the repair comment's first
// line alone: rows inserted under it lose the list.
func TestIssueFactsKeepARepairCommentWhole(t *testing.T) {
	store := migratedStore(t)
	const at = "2026-12-15 09:00:00"
	const merge = "2c53f5e0c818b1002789e876cd12a13300adb0e4"
	// The payloads go into a SQL literal, where \\n is the two characters JSON reads as a newline.
	comments := []struct{ id, body string }{
		{"repair", "Affected at merge " + merge + `:\\n\\nVLX-165, VLX-197\\n\\npython3 -I .legion/spec-change/route.py affected`},
		{"mention", "See the Affected at merge " + merge + `: record\\n\\nVLX-165`},
		{"long", strings.Repeat("x", 250) + `\\nsecond line`},
	}
	insert := func(project string, first int) {
		t.Helper()
		for i, c := range comments {
			dispatchRow(t, store, liveEvents, first+i, "comment.created", project, project+"-1", at, fmt.Sprintf(`{"id":"%s","body":"%s"}`, c.id, c.body))
		}
	}
	bodies := func(project string) string {
		t.Helper()
		return store.Query(t, telemetrytest.Admin, "SELECT record_id, arrayStringConcat(splitByChar('\\n', body), '|') "+
			"FROM events.issue_facts FINAL WHERE project = '"+project+"' AND issue_key = '"+project+"-1' ORDER BY event_id")
	}
	firstLine := strings.Repeat("x", 200)
	want := strings.Join([]string{
		"repair\tAffected at merge " + merge + ":||VLX-165, VLX-197||python3 -I .legion/spec-change/route.py affected",
		"mention\tSee the Affected at merge " + merge + ": record",
		"long\t" + firstLine,
	}, "\n")
	insert("RB", 9500001)
	if got := bodies("RB"); got != want {
		t.Errorf("events.issue_facts' bodies:\n got %s\nwant %s", got, want)
	}

	// The control: the DEFAULT the timeline migration made, read back from the store with the
	// repair alternative cut out of it.
	current := store.Query(t, telemetrytest.Admin, "SELECT default_expression FROM system.columns WHERE database = 'events' AND table = 'issue_facts' AND name = 'body'")
	current = strings.NewReplacer(`\\`, `\`, `\'`, `'`).Replace(current)
	const repairRule = `|Affected at merge [^\\s:]+:`
	if !strings.Contains(current, repairRule) {
		t.Fatalf("control: events.issue_facts' body DEFAULT holds no %q: %s", repairRule, current)
	}
	admin := store.Client(telemetrytest.Admin)
	// alter runs under ctx: the cleanup's is context.Background, since Go cancels t.Context before
	// a test's cleanups run, and the shared store must get its DEFAULT back even after a failure.
	alter := func(ctx context.Context, expression string) {
		t.Helper()
		statement := "ALTER TABLE events.issue_facts MODIFY COLUMN body String DEFAULT " + expression
		if err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	alter(t.Context(), strings.Replace(current, repairRule, "", 1))
	t.Cleanup(func() { alter(context.Background(), current) })
	insert("RC", 9500011)
	controlWant := strings.Replace(want, "||VLX-165, VLX-197||python3 -I .legion/spec-change/route.py affected", "", 1)
	if got := bodies("RC"); got != controlWant {
		t.Errorf("control: under the timeline migration's DEFAULT the bodies are\n %s\nwant\n %s", got, controlWant)
	}
}
