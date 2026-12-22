package runner

import (
	"strings"
	"testing"
)

func TestATruncatedStreamKeepsFailuresAndGivesNoPass(t *testing.T) {
	t.Parallel()
	const events = `{"id":{"testSummary":{"label":"//pkg:pass","configuration":{"id":"a"}}},"testSummary":{"overallStatus":"PASSED"}}
{"id":{"testSummary":{"label":"//pkg:fail","configuration":{"id":"a"}}},"testSummary":{"overallStatus":"FAILED"}}
{"id":{"targetCompleted":{"label":"//pkg:build","configuration":{"id":"a"}}},"completed":{"success":false}}
`
	const end = `{"id":{"buildToolLogs":{}},"lastMessage":true,"buildToolLogs":{}}` + "\n"
	for _, row := range []struct {
		name, tail, pass string
		complete         bool
	}{
		{"complete", end, "pass", true},
		{"valid prefix without last event", "", "not_run", false},
		{"cut inside an event", `{"id":{"testSummary":`, "not_run", false},
		{"malformed before last event", "not JSON\n" + end, "not_run", false},
		{"invalid UTF-8 before last event", `{"id":{"progress":{}},"progress":{"stdout":"` + "\xff" + `"}}` + "\n" + end, "not_run", false},
		{"trailing event after last event", end + `{"id":{"progress":{}}}` + "\n", "not_run", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			outcomes, complete, err := ReadTestOutcomes(strings.NewReader(events + row.tail))
			if err != nil || complete != row.complete {
				t.Fatalf("complete = %t, err = %v; want complete = %t and no read error", complete, err, row.complete)
			}
			if outcomes["//pkg:pass"] != row.pass || outcomes["//pkg:fail"] != "fail" || outcomes["//pkg:build"] != "fail" {
				t.Fatalf("outcomes = %v; want %s for //pkg:pass and fail for //pkg:fail and //pkg:build", outcomes, row.pass)
			}
		})
	}
}
