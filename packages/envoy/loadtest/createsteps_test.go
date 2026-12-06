package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// createLinesFixture holds the access-log lines of a Dispatch process's issue creates and other
// writes; its header says how they were captured.
const createLinesFixture = "testdata/create-lines-2026-12-02.txt"

// The sum is taken for each create that ran both steps, by the two members its own line names,
// near_copy_ms and related_check_ms: a create whose gate ended at its bound sums its bound, and a
// create refused with 409 (related_check_step refused), an import (near_copy_step external) and
// one refused before its gate (no member at all) each ran one step or none and are in no sum,
// while each step's times are over the creates that ran it. Every create of either version is a
// create, and no other line is: a comment and a read are passed over. The captured lines of a
// server read the same way.
func TestCreateStepsSumsTheStepsOfEachCreateThatRanBoth(t *testing.T) {
	line := func(method, route, status, elapsed, steps string) string {
		return `time=2026-12-02T21:52:01.799Z level=INFO msg="dispatch: request" method=` + method + ` route=` + route +
			` path=/x caller_kind=user caller=alice host=127.0.0.1:1 address=127.0.0.1 peer=127.0.0.1 user_agent=curl/8.14.1 status=` + status +
			` elapsed_ms=` + elapsed + ` bytes=10 db_ms=1 db_calls=1 db_wait_ms=0 roster_wait_ms=0` + steps
	}
	logged := strings.Join([]string{
		line("POST", "/api/v1/issues", "201", "100", " near_copy_step=ran near_copy_ms=10 related_check_step=ran related_check_ms=20"),
		line("POST", "/api/v2/issues", "201", "200", " near_copy_step=bound near_copy_ms=2000 related_check_step=ran related_check_ms=40"),
		line("POST", "/api/v1/issues", "409", "50", " near_copy_step=ran near_copy_ms=15 related_check_step=refused"),
		line("POST", "/api/v1/issues", "201", "80", " near_copy_step=external related_check_step=ran related_check_ms=30"),
		line("POST", "/api/v1/issues", "400", "5", ""),
		line("POST", "/api/v1/issues/{key}/comments", "201", "7", ""),
		line("GET", "/api/v1/issues", "200", "999", ""),
	}, "\n") + "\n"
	path := filepath.Join(t.TempDir(), "dispatch.log")
	if err := os.WriteFile(path, []byte(logged), 0o600); err != nil {
		t.Fatal(err)
	}
	steps, err := readCreateSteps([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	if steps.creates != 5 {
		t.Errorf("creates %d, want 5", steps.creates)
	}
	for _, read := range []struct {
		name      string
		got, want []float64
	}{
		{"the gate's times", steps.nearCopy.ms, []float64{10, 15, 2000}},
		{"the check's times", steps.relatedCheck.ms, []float64{20, 30, 40}},
		{"the sums", steps.bothMS, []float64{30, 2040}},
		{"the creates' times", steps.createMS, []float64{5, 50, 80, 100, 200}},
	} {
		if !slices.Equal(read.got, read.want) {
			t.Errorf("%s are %v, want %v", read.name, read.got, read.want)
		}
	}
	if want := map[string]int{"ran": 2, "bound": 1, "external": 1}; !maps.Equal(steps.nearCopy.words, want) {
		t.Errorf("near_copy_step words %v, want %v", steps.nearCopy.words, want)
	}
	if want := map[string]int{"ran": 3, "refused": 1}; !maps.Equal(steps.relatedCheck.words, want) {
		t.Errorf("related_check_step words %v, want %v", steps.relatedCheck.words, want)
	}
	var printed strings.Builder
	steps.print(&printed)
	if want := "both steps, summed: 2 creates ran both; ms p95 30.0, p99 30.0\n"; !strings.Contains(printed.String(), want) {
		t.Errorf("create-steps printed\n%s\nwant a line holding %q", printed.String(), want)
	}

	t.Run("the captured lines", func(t *testing.T) {
		captured, err := readCreateSteps([]string{createLinesFixture})
		if err != nil {
			t.Fatal(err)
		}
		// Seven creates: six ran the gate (all but the import), five ran the check (all but the
		// two refused with 409), and four ran both.
		if captured.creates != 7 || len(captured.nearCopy.ms) != 6 || len(captured.relatedCheck.ms) != 5 || len(captured.bothMS) != 4 {
			t.Errorf("the captured lines read as %d creates, %d gates, %d checks and %d sums, want 7, 6, 5 and 4",
				captured.creates, len(captured.nearCopy.ms), len(captured.relatedCheck.ms), len(captured.bothMS))
		}
		if want := map[string]int{"ran": 6, "external": 1}; !maps.Equal(captured.nearCopy.words, want) {
			t.Errorf("the captured near_copy_step words %v, want %v", captured.nearCopy.words, want)
		}
		if want := map[string]int{"ran": 5, "refused": 2}; !maps.Equal(captured.relatedCheck.words, want) {
			t.Errorf("the captured related_check_step words %v, want %v", captured.relatedCheck.words, want)
		}
	})
}
