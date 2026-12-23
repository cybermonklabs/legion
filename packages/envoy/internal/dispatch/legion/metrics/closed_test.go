package metrics

import (
	"reflect"
	"testing"
	"time"
)

func TestARunsEndIsAnInputTheFactsAreClosedAt(t *testing.T) {
	end := hour(30)
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).statusAt(hour(0), "in_progress").
		handedOff("implement", hour(2)).statusAt(hour(2), "testing").worked("tester", hour(2)).
		handedOff("test", hour(4)).statusAt(hour(4.25), "in_progress").
		stepRan("checker", hour(4), end, true)
	population := fixture(hour(-24), hour(36), issue)
	if got, want := timelineOf(population, issue), []string{"implementing 0-2", "testing 2-4", "step:checker 4-30", "implementing 30-36"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the fallback timeline is %v, want %v", got, want)
	}
	if checker := factsAt(population, nil)[issue.Key].Bars["checker"].Hours; checker != 26 {
		t.Fatalf("the computation at hour 36 gives the checker %g hours, want 26", checker)
	}
	closed, held := ProjectFactsClosed(population, nil)[issue.Key]
	if !held {
		t.Fatalf("no closed facts of %s", issue.Key)
	}
	if closed.AsOf.Before(end) {
		t.Errorf("the facts are closed at %s, before the run's end at %s", closed.AsOf.UTC(), end.UTC())
	}
	for _, moment := range []time.Time{hour(31), hour(36), hour(60)} {
		want := factsAt(population.at(moment), nil)[issue.Key]
		got := closed.FactsAt(moment)
		for _, role := range []string{"checker", "implementer", "tester"} {
			if got.Bars[role].Hours != want.Bars[role].Hours {
				t.Errorf("at hour %g the %s bar = %g hours closed and grown, want the computation's %g",
					moment.Sub(base).Hours(), role, got.Bars[role].Hours, want.Bars[role].Hours)
			}
		}
	}
}
