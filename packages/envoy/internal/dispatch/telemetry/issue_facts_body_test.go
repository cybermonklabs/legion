package telemetry_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

func issueFactsKeepARepairCommentWhole(t *testing.T, store *telemetrytest.Store) {
	const at = "2026-12-15 09:00:00"
	const merge = "2c53f5e0c818b1002789e876cd12a13300adb0e4"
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

	current := store.Query(t, telemetrytest.Admin, "SELECT default_expression FROM system.columns WHERE database = 'events' AND table = 'issue_facts' AND name = 'body'")
	current = strings.NewReplacer(`\\`, `\`, `\'`, `'`).Replace(current)
	const repairRule = `|Affected at merge [^\\s:]+:`
	if !strings.Contains(current, repairRule) {
		t.Fatalf("control: events.issue_facts' body DEFAULT holds no %q: %s", repairRule, current)
	}
	admin := store.Client(telemetrytest.Admin)
	alter := func(ctx context.Context, expression string) {
		t.Helper()
		statement := "ALTER TABLE events.issue_facts MODIFY COLUMN body String DEFAULT " + expression
		if err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	t.Cleanup(func() { alter(context.Background(), current) })
	alter(t.Context(), strings.Replace(current, repairRule, "", 1))
	insert("RC", 9500011)
	controlWant := strings.Replace(want, "||VLX-165, VLX-197||python3 -I .legion/spec-change/route.py affected", "", 1)
	if got := bodies("RC"); got != controlWant {
		t.Errorf("control: under the timeline migration's DEFAULT the bodies are\n %s\nwant\n %s", got, controlWant)
	}
}
