package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestThe5xxShareIsJudgedForEachFamilyKindAndEachRouteOverAThousandADay: the comments family's
// writes answer 5 of 1,000 requests 5xx, over 1 in 1,000, while its 100,000 reads answer none, so
// the family together (5 in 101,000) would pass. The judge holds the writes apart and fails them,
// passes the reads, and holds the write route of more than 1,000 a day alone too; a route of 1,000
// a day gets no 5xx line of its own.
func TestThe5xxShareIsJudgedForEachFamilyKindAndEachRouteOverAThousandADay(t *testing.T) {
	const comments = "/api/v1/issues/{key}/comments"
	delta := map[string]float64{}
	httpObs(delta, "GET", comments, "2xx", slices.Repeat([]float64{0.1}, 100_000)...)
	httpObs(delta, "POST", comments, "2xx", slices.Repeat([]float64{0.1}, 995)...)
	httpObs(delta, "POST", comments, "5xx", slices.Repeat([]float64{0.1}, 5)...)
	ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta},
		Families:   []routeClass{{familyComments, kindRead}, {familyComments, kindWrite}},
		RouteDaily: map[string]int64{"POST " + comments: 28_530, "GET " + comments: 1000}})
	for id, want := range map[string]measureState{
		"family.comments.write.5xx_rate":                    measureFail,
		"family.comments.read.5xx_rate":                     measurePass,
		"route.POST /api/v1/issues/{key}/comments.5xx_rate": measureFail,
	} {
		if m := measureByID(t, ms, id); m.State != want || !m.Gated {
			t.Errorf("%s is %s (gated %t), want a gated %s", id, m.State, m.Gated, want)
		}
	}
	if hasMeasure(ms, "route.GET /api/v1/issues/{key}/comments.5xx_rate") {
		t.Error("a route of 1,000 a day has a 5xx line of its own")
	}
}

// TestTheMeasuresOfAnEntryTheReplaySentShortAreUnmeasured: an entry the replay sent under 95% of
// its offer leaves every measure over its route's series unmeasured, naming it: its family and
// kind's, its route's and the global 5xx share; a family of no short entry is judged. judge-input
// takes the short entries from summary.json's unmeasured_entries and refuses one its plan lacks.
func TestTheMeasuresOfAnEntryTheReplaySentShortAreUnmeasured(t *testing.T) {
	const comments = "/api/v1/issues/{key}/comments"
	delta := map[string]float64{}
	httpObs(delta, "GET", comments, "2xx", slices.Repeat([]float64{0.1}, 1000)...)
	httpObs(delta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 1000)...)
	short := shortEntry{Entry: "GET " + comments, Method: "GET", Route: comments, Offered: 100, Sent: 80}
	ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta},
		Families:     []routeClass{{familyComments, kindRead}, {familyIssueRead, kindRead}},
		RouteDaily:   map[string]int64{"GET " + comments: 5000},
		ShortEntries: []shortEntry{short}})
	for _, id := range []string{"family.comments.read.p95", "family.comments.read.p99", "family.comments.read.5xx_rate",
		"route.GET /api/v1/issues/{key}/comments.p95", "route.GET /api/v1/issues/{key}/comments.5xx_rate", measureErrorsAll5xx} {
		if m := measureByID(t, ms, id); m.State != measureUnmeasured || !strings.Contains(m.Reason, "sent 80 of 100") {
			t.Errorf("%s is %s (%q), want unmeasured naming the short entry", id, m.State, m.Reason)
		}
	}
	if s := measureStateOf(t, ms, "family.issue-read.read.p95"); s != measurePass {
		t.Errorf("a family of no short entry is %s, want a pass", s)
	}

	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}, UnmeasuredEntries: []string{issueReadPlanned.Name}}})
	if j := readAssembledInput(t, dir); len(j.ShortEntries) != 1 || j.ShortEntries[0].Sent != issueReadPlanned.Sent || j.ShortEntries[0].Route != issueReadPlanned.Route {
		t.Errorf("judge-input's short entries %+v, want the issue read sent %d", j.ShortEntries, issueReadPlanned.Sent)
	}
	writeJudgeStepJSON(t, dir, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}, UnmeasuredEntries: []string{"GET /nowhere"}}})
	if err := runJudgeInput([]string{"-step", dir}); err == nil || !strings.Contains(err.Error(), "GET /nowhere") {
		t.Errorf("an unmeasured entry the plan lacks gave %v, want a refusal naming it", err)
	}
}

// TestAPartTheRunRanWhoseFileIsMissingIsUnmeasured: a run whose summary.json names its parts and
// whose step holds none of their files gives each part's lines unmeasured, naming the file: the
// probe's, the merges driver's, the effects', the pod restarts', the GitHub fake's and the lock
// waits'. A run that names none of them, with no such file, has no line of theirs, and so no
// pods.restarts read as 0.
func TestAPartTheRunRanWhoseFileIsMissingIsUnmeasured(t *testing.T) {
	dir := judgeInputFixture(t)
	for _, f := range []string{probeFile, pgStatementsFileName, podsWindowStartFile, podsWindowEndFile} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	writeJudgeStepJSON(t, dir, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}},
		Parts: []string{partProbe, partMerges, partEffects, partPodRestarts, partGitHubFake, partPGStatements}})
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	ms := runJudgeMeasures(in)
	for id, file := range map[string]string{
		"probe.events.leaks":  probeFile,
		measureHubDirtyAgeP99: mergesFile,
		measureEffectsLost:    effectsInputFile,
		measurePodsRestarts:   podsWindowStartFile,
		measureFakeUnhandled:  githubFakeFile,
		measureDBLockWaits:    pgStatementsFileName,
	} {
		m := measureByID(t, ms, id)
		if m.State != measureUnmeasured || !strings.Contains(m.Reason, file) {
			t.Errorf("%s is %s (%q), want unmeasured naming %s", id, m.State, m.Reason, file)
		}
		if m.Gated != (id != measureDBLockWaits) {
			t.Errorf("%s is gated %t", id, m.Gated)
		}
	}

	bare := judgeInputFixture(t)
	for _, f := range []string{podsWindowStartFile, podsWindowEndFile, pgStatementsFileName} {
		if err := os.Remove(filepath.Join(bare, f)); err != nil {
			t.Fatal(err)
		}
	}
	readAssembledInput(t, bare)
	in, _, err = readJudgeInput(bare)
	if err != nil {
		t.Fatal(err)
	}
	ms = runJudgeMeasures(in)
	for _, id := range []string{measurePodsRestarts, measureDBLockWaits} {
		if hasMeasure(ms, id) {
			t.Errorf("a run that names no part of its own has a %s line", id)
		}
	}
}

// TestTheRestartsOfTheWindowAreEachContainersRiseBetweenTheTwoListings: a container whose restart
// count rose between the window's start and end restarted in the window, with its last run's
// reason; one that held its count did not; a pod that started in the window counts its whole count;
// a pod of the start gone by the end is named, not counted.
func TestTheRestartsOfTheWindowAreEachContainersRiseBetweenTheTwoListings(t *testing.T) {
	var start, end kubePodList
	if err := json.Unmarshal([]byte(`{"items":[
		{"metadata":{"name":"api-a"},"status":{"containerStatuses":[{"name":"envoy-dispatch","restartCount":1},{"name":"pprof","restartCount":0}]}},
		{"metadata":{"name":"api-b"},"status":{"containerStatuses":[{"name":"envoy-dispatch","restartCount":0}]}},
		{"metadata":{"name":"old"},"status":{"containerStatuses":[{"name":"envoy-dispatch","restartCount":0}]}}]}`), &start); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"items":[
		{"metadata":{"name":"api-a"},"status":{"containerStatuses":[{"name":"envoy-dispatch","restartCount":3,"lastState":{"terminated":{"reason":"OOMKilled"}}},{"name":"pprof","restartCount":0}]}},
		{"metadata":{"name":"api-b"},"status":{"containerStatuses":[{"name":"envoy-dispatch","restartCount":0}]}},
		{"metadata":{"name":"new"},"status":{"containerStatuses":[{"name":"envoy-dispatch","restartCount":1,"lastState":{"terminated":{"reason":"Error"}}}]}}]}`), &end); err != nil {
		t.Fatal(err)
	}
	r := podRestartsOf(start, end)
	want := []containerRestart{{Pod: "api-a", Container: "envoy-dispatch", Restarts: 2, Reason: oomKilledReason}, {Pod: "new", Container: "envoy-dispatch", Restarts: 1, Reason: "Error"}}
	if r.Restarts != 3 || !slices.Equal(r.Containers, want) || !slices.Equal(r.Gone, []string{"old"}) {
		t.Errorf("restarts %+v, want 3 in %+v and old gone", r, want)
	}
	if m := r.measure(); m.State != measureFail || !strings.Contains(m.Reason, "OOMKilled") || !strings.Contains(m.Reason, "old") {
		t.Errorf("pods.restarts %+v, want a fail naming the OOM kill and the gone pod", m)
	}
}

// TestTheJudgesExitStatusTellsAVerdictFromAJudgeThatJudgedNothing: loadgen judge exits 1 for a
// failed gated measure and 2 for an unmeasured one, and 3 for a step it cannot read and 4 for a
// flag it refuses, so no status of a judge that judged nothing reads as a verdict.
func TestTheJudgesExitStatusTellsAVerdictFromAJudgeThatJudgedNothing(t *testing.T) {
	step := func(in judgeInputJSON) string {
		dir := t.TempDir()
		writeJudgeStepJSON(t, dir, judgeInputFile, in)
		return dir
	}
	failed := step(judgeInputJSON{Window: windowSeries{Delta: map[string]float64{}}, Restarts: &podRestarts{Restarts: 1}})
	unmeasured := step(judgeInputJSON{Window: windowSeries{Delta: map[string]float64{}}, Restarts: &podRestarts{},
		Unwritten: unwrittenPartLines(partEffects, "no effects.json")})
	for _, c := range []struct {
		name string
		args []string
		want int
	}{
		{"a failed measure", []string{"judge", "-step", failed}, exitFailed},
		{"an unmeasured measure", []string{"judge", "-step", unmeasured}, exitUnmeasured},
		{"a step with no judge input", []string{"judge", "-step", t.TempDir()}, exitJudgeInputError},
		{"no -step", []string{"judge"}, exitJudgeUsage},
		{"an unknown flag", []string{"judge", "-nosuch"}, exitJudgeUsage},
	} {
		var stdout, stderr bytes.Buffer
		if code, _ := runLoadgen(c.args, &stdout, &stderr); code != c.want {
			t.Errorf("%s: loadgen judge exits %d, want %d (stderr %q)", c.name, code, c.want, &stderr)
		}
	}
}

// TestTheLiveSessionsAreTheListenersAtTheWindowsEnd: the load lines read the sessions the
// listener lists at the window's end, not the registrations the run made, and a run that could not
// read them has its live-sessions lines unmeasured with the reason, never a count.
func TestTheLiveSessionsAreTheListenersAtTheWindowsEnd(t *testing.T) {
	sum := summary{Mix: &mixRecord{Sessions: 23_000}, Sessions: sessionsSummary{Registered: 30_000, ActiveAtWindowEnd: new(int64(22_000))}}
	f := loadFactsOf(metaFile{}, sum, mixDocument{}, winStart, winStart.Add(time.Hour))
	if f.SessionsHeld == nil || *f.SessionsHeld != 22_000 {
		t.Errorf("sessions held %v, want the listener's 22,000, not the 30,000 registrations", shown(f.SessionsHeld))
	}
	sum.Sessions.ActiveAtWindowEnd, sum.Sessions.ActiveError = nil, "GET listener/metrics: connection refused"
	ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Load: loadFactsOf(metaFile{}, sum, mixDocument{}, winStart, winStart.Add(time.Hour)), Floors: floorsTenfold})
	for _, id := range []string{measureLoadLiveSessions, measureLoadSessionsScheduled} {
		if m := measureByID(t, ms, id); m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "connection refused") {
			t.Errorf("%s with no reading is %+v, want unmeasured with the reason", id, m)
		}
	}
}

// TestTheCycleLineOfARunWithNoLinkIsReportedUngated: the replay sends no blocked_by write, so a run
// with no link reports effects.cross_project_cycles ungated with its reason, and a run with a
// cross-project cycle fails it gated; loadgen effects prints a line with no value without failing
// on it.
func TestTheCycleLineOfARunWithNoLinkIsReportedUngated(t *testing.T) {
	none := measureByID(t, evaluateEffects(effectsInput{Writes: []effectsWrite{{Kind: "comment", DBCount: 1}}}), measureEffectsCycles)
	if none.Gated || none.State != measureUnmeasured || !strings.Contains(none.Reason, "blocked_by") {
		t.Errorf("no link: %+v, want an ungated unmeasured line naming blocked_by", none)
	}
	cycle := []effectsLink{{FromProject: "A", FromKey: "A-1", ToProject: "B", ToKey: "B-1"}, {FromProject: "B", FromKey: "B-1", ToProject: "A", ToKey: "A-1"}}
	if m := measureByID(t, evaluateEffects(effectsInput{Links: cycle}), measureEffectsCycles); !m.Gated || m.State != measureFail {
		t.Errorf("a cross-project cycle: %+v, want a gated fail", m)
	}
	dir := t.TempDir()
	writeJudgeStepJSON(t, dir, effectsInputFile, effectsInput{Writes: []effectsWrite{{Kind: "comment", DBCount: 1}}})
	if err := runEffects([]string{"-step", dir}); err == nil || !strings.Contains(err.Error(), measureEffectsGaps) {
		t.Errorf("loadgen effects on a run with no issue created answered %v, want the unmeasured gated lines named", err)
	}
}

// TestTheResultsFamilyIsJudgedOverBothRoutes: one observation over the p95 or the p99 limit on
// either results route alone fails the family's measure, so the family is not judged on one route.
func TestTheResultsFamilyIsJudgedOverBothRoutes(t *testing.T) {
	for _, c := range []struct {
		id, route string
		from, to  float64
	}{
		{measureResultsP95, resultsV1, 0.3, 0.5}, {measureResultsP95, resultsV2, 0.3, 0.5},
		{measureResultsP99, resultsV1, 1, 2.5}, {measureResultsP99, resultsV2, 1, 2.5},
	} {
		delta := resultsWindow()
		moveObs(delta, "GET", c.route, "2xx", c.from, "2xx", c.to)
		if s := measureStateOf(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, ResultsMix: true}), c.id); s != measureFail {
			t.Errorf("one observation of %s over %s's limit: %s is %s, want a fail", c.route, c.id, c.id, s)
		}
	}
}
