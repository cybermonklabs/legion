package causepaths

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// The access log's lines in [from, to) are counted, by source; a line at to, a line before from
// and every other line are not.
func TestCountRequestsCountsTheAccessLogLinesInTheSpan(t *testing.T) {
	t.Parallel()
	from, to := hourStart, hourStart.Add(10*time.Second)
	var a, b logText
	a.request(from)
	a.request(from.Add(3 * time.Second))
	a.request(to)
	a.request(from.Add(-time.Millisecond))
	a.line(from.Add(time.Second), "INFO", "dispatch duty: leased pass ran", "lease=legion-facts")
	b.request(from.Add(9 * time.Second))
	rate, err := CountRequests([]longtx.Log{a.local("pod-a"), b.local("pod-b")}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if rate.Requests != 3 || rate.PerSecond != 0.3 || rate.BySource["pod-a"] != 2 || rate.BySource["pod-b"] != 1 {
		t.Errorf("the span counts %+v, want 3 requests (2 of pod-a, 1 of pod-b), 0.3 per second", rate)
	}
	if _, err := CountRequests(nil, to, from); err == nil {
		t.Error("an empty span counts")
	}
}

// hourOf is an hour's evidence: requests access lines spread over the hour from each pod of busy,
// and an acknowledgement of the observer in it from each pod of observed.
func hourOf(from time.Time, requests int, busy []string, observed []string) HourEvidence {
	evidence := HourEvidence{From: from}
	pods := map[string]*logText{}
	text := func(pod string) *logText {
		if pods[pod] == nil {
			pods[pod] = &logText{}
		}
		return pods[pod]
	}
	for _, pod := range busy {
		for i := range requests {
			text(pod).request(from.Add(time.Duration(i) * time.Hour / time.Duration(requests)))
		}
	}
	for _, pod := range observed {
		text(pod).line(from.Add(30*time.Minute), "INFO", longtx.CoveredMessage, "process=p-"+pod, "from="+rfc(from.Add(30*time.Minute-4*time.Second)))
	}
	for pod, log := range pods {
		evidence.Logs = append(evidence.Logs, log.local(pod))
	}
	return evidence
}

// The first hour after the roll that is as busy as the baseline and in which every process that
// served writes the transaction log is chosen; an hour below the baseline's rate, and one with a
// process that writes no transaction log, are not.
func TestChooseHourTakesTheFirstHourAsBusyAsTheBaselineWithTheLoggerOnEveryProcess(t *testing.T) {
	t.Parallel()
	baseline := Rate{From: hourStart.Add(-48 * time.Hour), To: hourStart.Add(-48*time.Hour + 100*time.Second), Requests: 10, PerSecond: 0.1}
	roll := hourStart.Add(-20 * time.Minute)
	hours := []HourEvidence{
		hourOf(hourStart, 200, []string{"pod-a"}, []string{"pod-a"}),
		hourOf(hourStart.Add(time.Hour), 400, []string{"pod-a", "pod-b"}, []string{"pod-a"}),
		hourOf(hourStart.Add(2*time.Hour), 400, []string{"pod-a", "pod-b"}, []string{"pod-a", "pod-b"}),
		hourOf(hourStart.Add(3*time.Hour), 400, []string{"pod-a"}, []string{"pod-a"}),
	}
	load, err := ChooseHour(baseline, roll, hours, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if load.Status != LoadQualified || !load.Chosen.Equal(hourStart.Add(2*time.Hour)) || len(load.Hours) != 3 {
		t.Fatalf("the load is %s, chosen %s, after %d hours; want the third hour, %s", load.Status, load.Chosen, len(load.Hours), hourStart.Add(2*time.Hour))
	}
	if why := strings.Join(load.Hours[0].Why, "; "); !strings.Contains(why, "below the baseline") {
		t.Errorf("the first hour, at 0.056 per second, is refused for %q, want its rate below the baseline's", why)
	}
	if why := strings.Join(load.Hours[1].Why, "; "); why != "pod-b writes no transaction log" {
		t.Errorf("the second hour is refused for %q, want pod-b's missing transaction log alone", why)
	}
	chosen, ok := load.ChosenHour()
	if !ok || chosen.Rate.Requests != 800 || len(chosen.Processes.Processes) != 2 || !chosen.Processes.Logger {
		t.Errorf("the chosen hour reads %+v (%t), want 800 requests of two processes that both write the log", chosen, ok)
	}
}

// With no qualifying hour the choice wants the next hour until the hours reach 7 days after the
// roll; then the production-load proof is pending.
func TestChooseHourIsPendingOnlyOnceTheHoursReachSevenDaysAfterTheRoll(t *testing.T) {
	t.Parallel()
	baseline := Rate{PerSecond: 0.1}
	roll := hourStart
	var hours []HourEvidence
	for i := range 167 {
		hours = append(hours, hourOf(hourStart.Add(time.Duration(i)*time.Hour), 10, []string{"pod-a"}, []string{"pod-a"}))
	}
	load, err := ChooseHour(baseline, roll, hours, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if load.Status != LoadMore || !load.Chosen.IsZero() {
		t.Errorf("167 quiet hours give %s (chosen %s), want the next hour asked for", load.Status, load.Chosen)
	}
	hours = append(hours, hourOf(hourStart.Add(167*time.Hour), 10, []string{"pod-a"}, []string{"pod-a"}))
	if load, err = ChooseHour(baseline, roll, hours, nil, ""); err != nil || load.Status != LoadPending {
		t.Errorf("168 quiet hours give %s (%v), want the proof pending", load.Status, err)
	}
}

// The hours start at the first whole hour after the roll and follow one another.
func TestChooseHourRefusesHoursThatDoNotFollowTheRoll(t *testing.T) {
	t.Parallel()
	roll := hourStart.Add(-20 * time.Minute)
	if got := FirstHour(roll); !got.Equal(hourStart) {
		t.Errorf("the first hour after %s is %s, want %s", roll, got, hourStart)
	}
	if got := FirstHour(hourStart); !got.Equal(hourStart) {
		t.Errorf("the first hour after a roll on the hour is %s, want that hour", got)
	}
	for what, hours := range map[string][]HourEvidence{
		"an hour before the first": {hourOf(hourStart.Add(-time.Hour), 1, nil, nil)},
		"a skipped hour":           {hourOf(hourStart, 1, nil, nil), hourOf(hourStart.Add(2*time.Hour), 1, nil, nil)},
	} {
		if _, err := ChooseHour(Rate{PerSecond: 1}, roll, hours, nil, ""); err == nil {
			t.Errorf("%s is judged", what)
		}
	}
}
