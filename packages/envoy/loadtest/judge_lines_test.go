package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestThe5xxShareIsJudgedForEachFamilyKindAndEachRouteOverAThousandADay: the comments family's
// writes answer 5 of 1,000 requests 5xx, over 1 in 1,000, while its 100,000 reads answer none, so
// the family together (5 in 101,000) would pass. The judge holds the writes apart and fails them,
// passes the reads, and holds the write route of more than 1,000 a day alone too; a route of 1,000
// a day gets no 5xx line of its own.
func TestThe5xxShareIsJudgedForEachFamilyKindAndEachRouteOverAThousandADay(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
// waits', and the one line each of the layout, the rollout, the background counts, the pre-window
// phase, the webhook sender and the stand-ins has for its file. The lock waits and the merges
// driver's lines are reported; the others are gated. A run that names none of them, with no such
// file, has no line of theirs, and so no pods.restarts read as 0.
func TestAPartTheRunRanWhoseFileIsMissingIsUnmeasured(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	for _, f := range []string{probeFile, pgStatementsFileName, podsWindowStartFile, podsWindowEndFile} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	writeJudgeStepJSON(t, dir, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}},
		Parts: []string{partProbe, partMerges, partEffects, partPodRestarts, partGitHubFake, partPGStatements,
			partLayout, partRollout, partBackground, partPhase, partWebhooks, partStandIns}})
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	ms := runJudgeMeasures(in)
	reported := []string{measureDBLockWaits, measureHubDirtyAgeP99, measureHubRecomputeP95, measureHubRecomputeP99, measureHubMergesUnacked, measureFakeUnhandled}
	for id, file := range map[string]string{
		"probe.events.leaks":    probeFile,
		measureHubDirtyAgeP99:   mergesFile,
		measureHubRecomputeP95:  mergesFile,
		measureHubRecomputeP99:  mergesFile,
		measureHubMergesUnacked: mergesFile,
		measureEffectsLost:      effectsInputFile,
		measurePodsRestarts:     podsWindowStartFile,
		measureFakeUnhandled:    githubFakeFile,
		measureDBLockWaits:      pgStatementsFileName,
		"part.layout":           layoutFileName,
		"part.rollout":          rolloutFileName,
		"part.background":       backgroundEndFile,
		"part.phase":            prewindowFile,
		"part.webhooks":         webhooksFile,
		"part.stand_ins":        standInsFileName,
	} {
		m := measureByID(t, ms, id)
		if m.State != measureUnmeasured || !strings.Contains(m.Reason, file) {
			t.Errorf("%s is %s (%q), want unmeasured naming %s", id, m.State, m.Reason, file)
		}
		if m.Gated == slices.Contains(reported, id) {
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
// a pod of the start gone by the end is named, not counted, and leaves the line unmeasured where no
// container restarted, since its restarts after the start are not read.
func TestTheRestartsOfTheWindowAreEachContainersRiseBetweenTheTwoListings(t *testing.T) {
	t.Parallel()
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
	kept := kubePodList{Items: start.Items[:2]}
	gone := podRestartsOf(start, kept)
	if m := gone.measure(); m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "old") {
		t.Errorf("pods.restarts of no restart beside the gone pod old is %+v, want unmeasured naming it", m)
	}
	if m := podRestartsOf(start, start).measure(); m.State != measurePass || m.Value == nil || *m.Value != 0 {
		t.Errorf("pods.restarts of two equal listings is %+v, want a pass at 0", m)
	}
}

// TestOnePodListingAloneLeavesTheRestartsUnmeasured: a step that holds the pods at one end of the
// window and not the other is judged, its pods.restarts one line, unmeasured, naming the listing it
// lacks, whether or not the run named its pod_restarts part.
func TestOnePodListingAloneLeavesTheRestartsUnmeasured(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{podsWindowStartFile, podsWindowEndFile} {
		for _, parts := range [][]string{nil, {partPodRestarts}} {
			dir := judgeInputFixture(t)
			if err := os.Remove(filepath.Join(dir, missing)); err != nil {
				t.Fatal(err)
			}
			writeJudgeStepJSON(t, dir, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}}, Parts: parts})
			readAssembledInput(t, dir)
			in, _, err := readJudgeInput(dir)
			if err != nil {
				t.Fatal(err)
			}
			var lines []measure
			for _, m := range runJudgeMeasures(in) {
				if m.ID == measurePodsRestarts {
					lines = append(lines, m)
				}
			}
			if len(lines) != 1 || lines[0].State != measureUnmeasured || !lines[0].Gated || !strings.Contains(lines[0].Reason, missing) {
				t.Errorf("a step without %s (parts %v) has the pods.restarts lines %+v, want one gated line unmeasured naming it", missing, parts, lines)
			}
		}
	}
}

// TestTheJudgesExitStatusTellsAVerdictFromAJudgeThatJudgedNothing: loadgen judge exits 1 for a
// failed gated measure and 2 for an unmeasured one, and 3 for a step it cannot read and 4 for a
// flag it refuses, so no status of a judge that judged nothing reads as a verdict.
func TestTheJudgesExitStatusTellsAVerdictFromAJudgeThatJudgedNothing(t *testing.T) {
	t.Parallel()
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
// read them has its live-sessions lines unmeasured with the reason, never a count, beside the
// reason of a loadgen pr-subscribers record that cannot say how many of its sessions it held.
func TestTheLiveSessionsAreTheListenersAtTheWindowsEnd(t *testing.T) {
	t.Parallel()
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
	unread := loadFactsOf(metaFile{}, sum, mixDocument{}, winStart, winStart.Add(time.Hour))
	unread.Subscribers, unread.SubscribersReason = prSubscribersHeld(prSubscribersRecord{Sessions: make([]prSubscriberRecord, 740)}, winStart.Add(time.Hour))
	ms = runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Load: unread, Floors: floorsTenfold})
	for _, id := range []string{measureLoadLiveSessions, measureLoadSessionsScheduled} {
		m := measureByID(t, ms, id)
		for _, want := range []string{"connection refused", "holds no end of loadgen pr-subscribers"} {
			if m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, want) {
				t.Errorf("%s with no reading and a subscribers record of no end is %+v, want unmeasured saying %q", id, m, want)
			}
		}
	}
}

// TestTheLiveSessionsLeaveOutThePullRequestSubscribers: loadgen pr-subscribers' sessions are no
// session of the mix, whose population stands for production's whole, so a step whose record says
// it held N sessions to the window's end judges both live-sessions lines on the listener's count
// less N, each reason giving the count, N and the result; a step with no subscribers judges the
// listener's count. A record that cannot say how many it held at the window's end (a heartbeat the
// listener refused) and a run that ran the part with no record leave both lines unmeasured, saying
// why, never a count.
func TestTheLiveSessionsLeaveOutThePullRequestSubscribers(t *testing.T) {
	t.Parallel()
	judge := func(t *testing.T, parts []string, rec *prSubscribersRecord) (measure, measure) {
		t.Helper()
		dir := judgeInputFixture(t)
		writeJudgeStepJSON(t, dir, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}, Sessions: 23_000},
			Sessions: sessionsSummary{ActiveAtWindowEnd: new(int64(23_740))}, Parts: parts})
		if rec != nil {
			writeJudgeStepJSON(t, dir, prSubscribersFile, *rec)
		}
		readAssembledInput(t, dir)
		in, _, err := readJudgeInput(dir)
		if err != nil {
			t.Fatal(err)
		}
		ms := runJudgeMeasures(in)
		return measureByID(t, ms, measureLoadLiveSessions), measureByID(t, ms, measureLoadSessionsScheduled)
	}
	ended := winStart.Add(24 * time.Hour)
	held := prSubscribersRecord{PullRequests: 2400, Sessions: make([]prSubscriberRecord, 740), Ended: &ended,
		Delivery: &sessionDeliverySummary{ConsumerSessions: 740}}
	live, share := judge(t, []string{partPRSubscribers}, &held)
	if live.Value == nil || *live.Value != 23_000 || share.Value == nil || *share.Value != 1 {
		t.Errorf("with 740 subscribers held of the listener's 23,740 the lines are %s and %s, want 23,000 and 1", fmtFloatPtr(live.Value), fmtFloatPtr(share.Value))
	}
	for _, m := range []measure{live, share} {
		for _, want := range []string{"23000", "the listener's 23740 live sessions", "less the 740 of loadgen pr-subscribers"} {
			if !strings.Contains(m.Reason, want) {
				t.Errorf("%s's reason %q does not say %q", m.ID, m.Reason, want)
			}
		}
	}
	if live, _ := judge(t, nil, nil); live.Value == nil || *live.Value != 23_740 {
		t.Errorf("with no subscribers the live sessions are %s, want the listener's 23,740", fmtFloatPtr(live.Value))
	}
	refused := held
	refused.HeartbeatErrors = 3
	for name, c := range map[string]struct {
		rec  *prSubscribersRecord
		want string
	}{
		"a refused heartbeat": {&refused, "refused 3 of loadgen pr-subscribers' heartbeats"},
		"no record":           {nil, "the step holds no " + prSubscribersFile},
	} {
		live, share := judge(t, []string{partPRSubscribers}, c.rec)
		for _, m := range []measure{live, share} {
			if m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, c.want) {
				t.Errorf("%s: %s is %+v, want unmeasured saying %q", name, m.ID, m, c.want)
			}
		}
	}
}

// TestTheCycleLineOfARunWithNoLinkIsReportedUngated: the replay sends no blocked_by write, so a run
// with no link reports effects.cross_project_cycles ungated with its reason, and a run with a
// cross-project cycle fails it gated; loadgen effects prints a line with no value without failing
// on it.
func TestTheCycleLineOfARunWithNoLinkIsReportedUngated(t *testing.T) {
	t.Parallel()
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

func TestTheResultsFamilyIsJudgedOverBothRoutes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		id, route string
		from, to  float64
	}{
		{measureResultsP95, resultsV1, 0.3, 0.5}, {measureResultsP95, resultsV2, 0.3, 0.5},
		{measureResultsP99, resultsV1, 1, 2.5}, {measureResultsP99, resultsV2, 1, 2.5},
	} {
		delta := resultsWindow()
		moveObs(delta, "GET", c.route, "2xx", c.from, "2xx", c.to)
		ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, ResultsMix: true})
		if m := measureByID(t, ms, c.id); m.State != measureFail || m.Gated {
			t.Errorf("one observation of %s over %s's limit: %s is %s (gated %t), want a reported fail", c.route, c.id, c.id, m.State, m.Gated)
		}
		if code, named := reportExit(ms); slices.Contains(named, c.id) {
			t.Errorf("one observation of %s over %s's limit exits %d naming %v, the reported %s among them", c.route, c.id, code, named, c.id)
		}
	}
}

// TestTheHubStoreLinesGiveEachClaimsPeakReportedNotGated: a run that ran its hub_store part has one
// reported line for each hub pod, its claim's peak use in GiB against the store watch's 80% of the
// claim, with the claim, the peak's time and the claim's sizing from the run's inputs in its
// reason; a pod no read reached is unmeasured, naming its failed reads; a step without
// hub-store.json has each pod's line unmeasured, naming the file; and no line of them decides the
// verdict.
func TestTheHubStoreLinesGiveEachClaimsPeakReportedNotGated(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}}, Parts: []string{partHubStore}})
	size, under, over := int64(122406567936), int64(85684596736), int64(97925255168)
	writeJudgeStepJSON(t, dir, hubStoreFile, hubStoreRecord{StopPct: 80, PollSeconds: 20, Sizing: &hubStoreSizing{WriteBytesPerSecond: 1351454,
		RateMultiple: 10, BackgroundMultiple: 10, PhaseSeconds: 3600, WarmupSeconds: 30, WindowSeconds: 3600, NeedBytes: 97710124200, ClaimBytes: size}, Pods: []hubStorePod{
		{Pod: "nats-0", SizeBytes: &size, PeakUsedBytes: &under, PeakAt: "2026-12-20T10:00:00Z", Readings: 400},
		{Pod: "nats-1", SizeBytes: &size, PeakUsedBytes: &over, PeakAt: "2026-12-20T11:00:00Z", Readings: 400},
		{Pod: "nats-2", Errors: 400, LastError: "df of /data in nats-2 failed (exit 1): container not found"},
	}})
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	ms := runJudgeMeasures(in)
	for _, c := range []struct {
		pod    string
		state  measureState
		value  string
		reason []string
	}{
		{"nats-0", measurePass, "79.80", []string{"peak 79.8 GiB of the 114.0 GiB claim (70.0%) at 2026-12-20T10:00:00Z", "80%",
			"the claim, 114 GiB, was sized for the run's writes, 1351454 B/s × (10 × (30 + 3600 s) + 10 × 3600 s of pre-window phase) = 91.0 GiB"}},
		{"nats-1", measureFail, "91.20", []string{"peak 91.2 GiB of the 114.0 GiB claim (80.0%) at 2026-12-20T11:00:00Z"}},
		{"nats-2", measureUnmeasured, "", []string{"no reading of nats-2's data volume", "400 reads failed", "container not found"}},
	} {
		m := measureByID(t, ms, "nats.store."+c.pod+".peak")
		if m.Gated || m.State != c.state || m.Unit != unitGiB {
			t.Errorf("%s's line is %+v, want reported (not gated), %s, in GiB", c.pod, m, c.state)
		}
		if got := fmtFloatPtr(m.Value); c.value != "" && (m.Value == nil || strconv.FormatFloat(*m.Value, 'f', 2, 64) != c.value) {
			t.Errorf("%s's peak is %s GiB, want %s", c.pod, got, c.value)
		}
		if c.value != "" && (m.Limit == nil || strconv.FormatFloat(*m.Limit, 'f', 2, 64) != "91.20") {
			t.Errorf("%s's limit is %s, want 80%% of its 114 GiB claim, 91.20 GiB", c.pod, fmtFloatPtr(m.Limit))
		}
		for _, want := range c.reason {
			if !strings.Contains(m.Reason, want) {
				t.Errorf("%s's reason %q does not say %q", c.pod, m.Reason, want)
			}
		}
	}
	if _, named := reportExit(ms); slices.ContainsFunc(named, func(id string) bool { return strings.HasPrefix(id, "nats.store.") }) {
		t.Errorf("the verdict names a hub store line: %v", named)
	}

	if err := os.Remove(filepath.Join(dir, hubStoreFile)); err != nil {
		t.Fatal(err)
	}
	readAssembledInput(t, dir)
	if in, _, err = readJudgeInput(dir); err != nil {
		t.Fatal(err)
	}
	ms = runJudgeMeasures(in)
	for _, pod := range hubStorePods {
		m := measureByID(t, ms, "nats.store."+pod+".peak")
		if m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, hubStoreFile) {
			t.Errorf("with no %s, %s's line is %+v, want reported unmeasured naming the file", hubStoreFile, pod, m)
		}
	}
}

// The bus_stream part's line, reported, names the run's bus stream, its allow_batched and how it was
// set, its allow_atomic and its dispatch.stream-generation metadata as the copy's NATS gave them:
// each as the stream info holds it, and absent, never false, where it holds none; allow_batched
// "set by the run's setup" where bus-stream.json says up --bus-allow-batched set it
// (allow_batched_set_by_setup), "as made" otherwise, true included. It then names the
// DISPATCH_OUTBOX_LANE_WINDOW up --outbox-lane-window set (outbox_lane_window_set_by_setup), or
// none, and each Dispatch pod's own value as bus-stream.json read it back (dispatch_pods), unset
// where the pod has none, so a pod at the server's default shows beside a setup that set 1. A step
// without bus-stream.json has the line unmeasured, naming the file.
func TestTheBusStreamLineNamesAllowBatchedAndHowItWasSet(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}}, Parts: []string{partBusStream}})
	line := func(raw string) measure {
		t.Helper()
		_ = os.Remove(filepath.Join(dir, busStreamFile))
		if raw != "" {
			if err := os.WriteFile(filepath.Join(dir, busStreamFile), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		readAssembledInput(t, dir)
		in, _, err := readJudgeInput(dir)
		if err != nil {
			t.Fatal(err)
		}
		ms := runJudgeMeasures(in)
		if _, named := reportExit(ms); slices.Contains(named, measureBusStream) {
			t.Errorf("the verdict names the bus stream line: %v", named)
		}
		return measureByID(t, ms, measureBusStream)
	}
	const of = "the bus stream ENVOY_NOTIFICATIONS as the copy's NATS gave it once the copy was up: "
	for _, c := range []struct{ raw, want string }{
		{`{"config":{"name":"ENVOY_NOTIFICATIONS","num_replicas":3,"allow_batched":true,"metadata":{"dispatch.stream-generation":"9","_nats.ver":"2.15.4"}},"state":{"messages":4},"allow_batched_set_by_setup":true,` +
			`"outbox_lane_window_set_by_setup":1,"dispatch_pods":[{"pod":"dispatch-a1","outbox_lane_window":"1"},{"pod":"dispatch-a2","outbox_lane_window":null},{"pod":"dispatch-worker-w1","outbox_lane_window":"1"}]}`,
			of + "allow_batched true, set by the run's setup; allow_atomic absent; dispatch.stream-generation 9; " +
				"the run's setup set DISPATCH_OUTBOX_LANE_WINDOW 1, and each Dispatch pod has: dispatch-a1 1, dispatch-a2 unset, dispatch-worker-w1 1"},
		{`{"config":{"name":"ENVOY_NOTIFICATIONS","num_replicas":3,"allow_batched":true,"allow_atomic":false,"metadata":{"dispatch.stream-generation":"9"}},"state":{"messages":4},"dispatch_pods":[{"pod":"dispatch-5d9c"}]}`,
			of + "allow_batched true, as made; allow_atomic false; dispatch.stream-generation 9; the run's setup set no DISPATCH_OUTBOX_LANE_WINDOW, and each Dispatch pod has: dispatch-5d9c unset"},
		{`{"config":{"name":"ENVOY_NOTIFICATIONS","num_replicas":3,"allow_batched":false,"allow_atomic":true,"metadata":{"dispatch.stream-generation":"9"}},"state":{"messages":4},"dispatch_pods":[{"pod":"dispatch-5d9c","outbox_lane_window":"200"}]}`,
			of + "allow_batched false, as made; allow_atomic true; dispatch.stream-generation 9; the run's setup set no DISPATCH_OUTBOX_LANE_WINDOW, and each Dispatch pod has: dispatch-5d9c 200"},
		{`{"config":{"name":"ENVOY_NOTIFICATIONS","num_replicas":3},"state":{"messages":4}}`,
			of + "allow_batched absent, as made; allow_atomic absent; dispatch.stream-generation absent; the run's setup set no DISPATCH_OUTBOX_LANE_WINDOW, and each Dispatch pod has: no pod read"},
	} {
		if m := line(c.raw); m.Gated || m.State != measurePass || m.Reason != c.want {
			t.Errorf("from %s the line is %+v, want reported: %q", c.raw, m, c.want)
		}
	}
	if m := line(""); m.Gated || m.State != measureUnmeasured || !strings.Contains(m.Reason, busStreamFile) {
		t.Errorf("with no %s the line is %+v, want reported unmeasured naming the file", busStreamFile, m)
	}
}

// The outbox part's lines, each reported and none gated: each Dispatch pod's /healthz before any
// load as outbox-healthz.json holds it, a field a build lacks named absent; each outcome of
// envoy_dispatch_outbox_windows_total summed over the window scrape's processes at the window's
// start and end, from the last scrape completed by each edge (a process started in the window
// counts from 0), with the delta as the value; and envoy_dispatch_outbox_oldest_unsent_seconds over
// the outbox watch's rounds, the most any pod served each round: its maximum and the longest gap
// between two rounds that read it, and a line naming each run of values and each gap of 60 s or
// more. A part whose files are missing has its lines unmeasured.
func TestTheOutboxLinesReportTheHealthzReadTheLaneRunsAndTheOldestUnsent(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}}, Parts: []string{partOutbox}})
	windows := func(batch, stopped, one float64) map[string]float64 {
		return map[string]float64{
			metricKey(outboxWindowsMetric, map[string]string{"outcome": "batch"}):         batch,
			metricKey(outboxWindowsMetric, map[string]string{"outcome": "stopped"}):       stopped,
			metricKey(outboxWindowsMetric, map[string]string{"outcome": "one_at_a_time"}): one,
		}
	}
	at := func(d time.Duration) time.Time { return winStart.Add(d) }
	scrape := func(d time.Duration, s map[string]float64) processScrape {
		return processScrape{At: at(d), CompletedAt: at(d + time.Second), Series: s}
	}
	var procs []byte
	for _, rec := range []judgeProcessRecord{
		{Address: "10.0.0.1:8766", Scrapes: []processScrape{scrape(-5*time.Second, windows(10, 1, 0)),
			scrape(10*time.Minute, windows(40, 1, 0)), scrape(29*time.Minute, windows(70, 2, 3)), scrape(31*time.Minute, windows(90, 2, 3))}},
		{Address: "10.0.0.2:8766", StartTime: at(5 * time.Minute), Scrapes: []processScrape{scrape(5*time.Minute, windows(0, 0, 0)),
			scrape(28*time.Minute, windows(5, 0, 1)), scrape(31*time.Minute, windows(9, 0, 1))}},
	} {
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		procs = append(append(procs, line...), '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, judgeProcessesFile), procs, 0o600); err != nil {
		t.Fatal(err)
	}
	writeJudgeStepJSON(t, dir, outboxHealthzFile, json.RawMessage(`{"lane_window":null,"checked":false,"problems":null,"pods":[
		{"pod":"dispatch-a1","status":200,"healthz":{"ok":true,"outbox_inbox":"confirmed","outbox_one_at_a_time":false},"error":null,"no_fast_batch_line":false},
		{"pod":"dispatch-w1","status":200,"healthz":{"ok":true},"error":null,"no_fast_batch_line":true}]}`))
	t0 := at(-10 * time.Minute).Unix()
	var watch strings.Builder
	for _, s := range []struct {
		at    int64
		pod   string
		value string
	}{
		{t0, "dispatch-a1", "0"}, {t0, "dispatch-w1", "null"}, {t0 + 10, "dispatch-a1", "30"}, {t0 + 20, "dispatch-a1", "65"},
		{t0 + 50, "dispatch-a1", "null"}, {t0 + 90, "dispatch-w1", "70"}, {t0 + 100, "dispatch-a1", "10"},
	} {
		fmt.Fprintf(&watch, `{"at":%d,"pod":%q,"oldest_unsent_seconds":%s,"sent":4,"windows":{}}`+"\n", s.at, s.pod, s.value)
	}
	if err := os.WriteFile(filepath.Join(dir, outboxWatchFile), []byte(watch.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	ms := runJudgeMeasures(in)
	stamp := func(seconds int64) string { return time.Unix(t0+seconds, 0).UTC().Format(time.RFC3339) }
	const read = "envoy_dispatch_outbox_oldest_unsent_seconds, read every Dispatch pod's /metrics from before the pre-window phase to the window's end (outbox-watch.jsonl): "
	for _, c := range []struct {
		id     string
		value  float64
		reason string
	}{
		{measureOutboxHealthz, 0, "each Dispatch pod's /healthz before any load: dispatch-a1 200 ok true, outbox_inbox \"confirmed\", outbox_one_at_a_time false; " +
			"dispatch-w1 200 ok true, outbox_inbox absent, outbox_one_at_a_time absent, its log holds the line that the stream takes no fast batch; " +
			"the run set no --outbox-lane-window, so nothing was checked"},
		{"outbox.windows.batch", 65, `envoy_dispatch_outbox_windows_total{outcome="batch"} summed over each Dispatch process's scrape: 10 at the window's start, 75 at its end, 65 in the window`},
		{"outbox.windows.stopped", 1, `envoy_dispatch_outbox_windows_total{outcome="stopped"} summed over each Dispatch process's scrape: 1 at the window's start, 2 at its end, 1 in the window`},
		{"outbox.windows.one_at_a_time", 4, `envoy_dispatch_outbox_windows_total{outcome="one_at_a_time"} summed over each Dispatch process's scrape: 0 at the window's start, 4 at its end, 4 in the window`},
		{measureOutboxUnsentRunMax, 70, read + "5 samples in 6 rounds from " + stamp(0) + " to " + stamp(100) + "; the most 70 s at " + stamp(90) +
			"; the longest gap between two samples 70 s from " + stamp(20)},
		{measureOutboxUnsentOverLine, 2, read + "60 s or more from " + stamp(20) + " to " + stamp(90) + ", at most 70 s; a gap of 70 s from " + stamp(20) + " to " + stamp(90)},
	} {
		m := measureByID(t, ms, c.id)
		if m.Gated || m.State != measurePass || m.Reason != c.reason || (c.id != measureOutboxHealthz && (m.Value == nil || *m.Value != c.value)) {
			t.Errorf("%s is %+v (value %v), want reported at %g: %q", c.id, m, m.Value, c.value, c.reason)
		}
	}
	if _, named := reportExit(ms); slices.ContainsFunc(named, func(id string) bool { return strings.HasPrefix(id, "outbox.") }) {
		t.Errorf("the verdict names an outbox line: %v", named)
	}
	database := fmt.Sprintf(`{"at":%[1]d,"pod":"dispatch-a1","oldest_unsent_seconds":null,"sent":null,"windows":{}}
{"at":%[1]d,"pod":"postgres-0","oldest_unsent_seconds":4,"sent":null,"events_updated":12,"windows":{}}
{"at":%[2]d,"pod":"postgres-0","oldest_unsent_seconds":6,"sent":null,"events_updated":15,"windows":{}}
`, t0, t0+10)
	if err := os.WriteFile(filepath.Join(dir, outboxWatchFile), []byte(database), 0o600); err != nil {
		t.Fatal(err)
	}
	readAssembledInput(t, dir)
	if in, _, err = readJudgeInput(dir); err != nil {
		t.Fatal(err)
	}
	if m := measureByID(t, runJudgeMeasures(in), measureOutboxUnsentRunMax); m.Value == nil || *m.Value != 6 ||
		!strings.Contains(m.Reason, ", and in 2 rounds, where no pod served it, the same age read from the database: 2 samples in 2 rounds") {
		t.Errorf("the run's oldest-unsent line over the database's rows is %+v, want 6 with the words that they are the database's", m)
	}
	if err := os.Remove(filepath.Join(dir, outboxWatchFile)); err != nil {
		t.Fatal(err)
	}
	readAssembledInput(t, dir)
	if in, _, err = readJudgeInput(dir); err != nil {
		t.Fatal(err)
	}
	if m := measureByID(t, runJudgeMeasures(in), measureOutboxUnsentRunMax); m.State != measureUnmeasured || !strings.Contains(m.Reason, outboxWatchFile) {
		t.Errorf("with no %s the run's oldest-unsent line is %+v, want unmeasured naming the file", outboxWatchFile, m)
	}
}

// TestTheOutboxDumpLineNamesEachDumpedPodItsRoleAndTime: the outbox part's dump line is reported and
// never gated. A step without outbox-dump.json dumped no Dispatch pod; a step with one counts the pods
// sent SIGQUIT and names why, the holder, and each pod's role, time and saved log in the order sent,
// standbys first. An unwritten outbox part leaves the line unmeasured.
func TestTheOutboxDumpLineNamesEachDumpedPodItsRoleAndTime(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}}, Parts: []string{partOutbox}})
	writeJudgeStepJSON(t, dir, outboxHealthzFile, json.RawMessage(`{"lane_window":null,"checked":false,"problems":null,"pods":[]}`))
	if err := os.WriteFile(filepath.Join(dir, outboxWatchFile), []byte(`{"at":1800000000,"pod":"dispatch-a1","oldest_unsent_seconds":90,"sent":12,"windows":{}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	line := func() measure {
		t.Helper()
		readAssembledInput(t, dir)
		in, _, err := readJudgeInput(dir)
		if err != nil {
			t.Fatal(err)
		}
		ms := runJudgeMeasures(in)
		if _, named := reportExit(ms); slices.Contains(named, measureOutboxDump) {
			t.Errorf("the verdict names %s: %v", measureOutboxDump, named)
		}
		return measureByID(t, ms, measureOutboxDump)
	}
	const none = "no Dispatch pod was dumped in this step: it holds no outbox-dump.json, which the run writes once, at the first read of each Dispatch pod's outbox series that finds the oldest unsent event 60 s old or more and the sends unchanged for 60 s"
	if m := line(); m.Gated || m.State != measurePass || m.Value == nil || *m.Value != 0 || m.Reason != none {
		t.Errorf("with no %s the dump line is %+v (value %v), want reported at 0: %q", outboxDumpFile, m, m.Value, none)
	}
	writeJudgeStepJSON(t, dir, outboxDumpFile, json.RawMessage(`{"why":{"oldest_unsent_seconds":90,"sent":12,"unchanged_since":1800000000,"at":1800000070},
		"holder":{"pod":"dispatch-a1","instance":"i-7"},"pods":[
		{"pod":"dispatch-a2","role":"standby","at":"2027-01-15T08:01:10Z","sent":true,"log":"goroutines-dispatch-a2.log"},
		{"pod":"dispatch-worker-w1","role":"standby","at":"2027-01-15T08:01:11Z","sent":false,"log":null},
		{"pod":"dispatch-a1","role":"holder","at":"2027-01-15T08:01:12Z","sent":true,"log":null}]}`))
	const dumped = "the outbox stood still, its oldest unsent event 90 s old and its sends unchanged at 12 since 2027-01-15T08:00:00Z, " +
		"so each Dispatch pod's envoy-dispatch was sent SIGQUIT, standbys first and the holder dispatch-a1 (instance i-7) last: " +
		"dispatch-a2, the standby, at 2027-01-15T08:01:10Z, its goroutines in goroutines-dispatch-a2.log; " +
		"dispatch-worker-w1, the standby, at 2027-01-15T08:01:11Z, the SIGQUIT not delivered; " +
		"dispatch-a1, the holder, at 2027-01-15T08:01:12Z, no log of its dumped container read"
	if m := line(); m.Gated || m.State != measurePass || m.Value == nil || *m.Value != 3 || m.Reason != dumped {
		t.Errorf("with a dump of three pods the dump line is %+v (value %v), want reported at 3: %q", m, m.Value, dumped)
	}
	writeJudgeStepJSON(t, dir, outboxDumpFile, json.RawMessage(`{"why":{"oldest_unsent_seconds":61,"sent":0,"unchanged_since":1800000000,"at":1800000060},
		"holder":null,"pods":[{"pod":"dispatch-a1","role":"standby","at":"2027-01-15T08:01:00Z","sent":true,"log":"goroutines-dispatch-a1.log"}]}`))
	if m := line(); m.Value == nil || *m.Value != 1 || !strings.Contains(m.Reason, "standbys first, no pod's log naming a holder: dispatch-a1, the standby,") {
		t.Errorf("with a dump and no holder the dump line is %+v, want it to say no pod's log named a holder", m)
	}
	if err := os.Remove(filepath.Join(dir, outboxHealthzFile)); err != nil {
		t.Fatal(err)
	}
	if m := line(); m.State != measureUnmeasured {
		t.Errorf("with the outbox part unwritten the dump line is %+v, want unmeasured", m)
	}
}

func ciLaneLine(t *testing.T, dir, raw string) (measure, []string) {
	t.Helper()
	_ = os.Remove(filepath.Join(dir, ciLaneFile))
	if raw != "" {
		if err := os.WriteFile(filepath.Join(dir, ciLaneFile), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	ms := runJudgeMeasures(in)
	_, named := reportExit(ms)
	return measureByID(t, ms, measureCILaneMode), named
}

func ciLaneFixture(t *testing.T) string {
	t.Helper()
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned}}, Parts: []string{partCILane}})
	return dir
}

const (
	ciLaneWindowServing  = `"window":{"at":"2026-12-24T10:30:00Z","mode":"serving","check_runs":true}`
	ciLaneMain           = "8badd79155ba78e2fa01a3d4a4b10ad1c3a7d75b"
	ciLaneBackfillCommit = "e3ca0b8513e3ca0b8513e3ca0b8513e3ca0b8513"
	ciLaneHead           = "fae26a71d2fae26a71d2fae26a71d2fae26a71d2"
	ciLaneBackfillJSON   = `"backfill":{"started_at":"2026-12-24T09:12:00Z","ended_at":"2026-12-24T10:02:30Z","heads_listed":1300,"heads_written":1234,"objects_published":5678,` +
		`"last_line":"ci-backfill: started 2026-12-24T09:12:00Z","spacing":"50ms","fake_core_limit":250000,"fake_core_limit_after":15000,` +
		`"commit":"` + ciLaneBackfillCommit + `","image":"ghcr.io/cybermonklabs/legion/envoy@sha256:bb","pod":"ci-backfill","measured_commit":"` + ciLaneMain + `","head":"` + ciLaneHead + `"}`
)

func TestTheCILaneLineNamesTheModeTheSwitchAndTheBackfill(t *testing.T) {
	t.Parallel()
	dir := ciLaneFixture(t)
	line := func(raw string) measure {
		t.Helper()
		m, named := ciLaneLine(t, dir, raw)
		if slices.Contains(named, measureCILaneMode) {
			t.Errorf("the verdict names the CI lane line: %v", named)
		}
		return m
	}
	const why = "--ci-lane serve, and the copy serves the CI lane as restored, from its latest control, generation 3"
	switched := `{"copied":{"generation":3,"op":"activate","serving":true},"switched":true,"why":"` + why + `","suspended":4,"activated":5,`
	fromBackfill := "envoy-dispatch of backfill commit " + ciLaneBackfillCommit + " (image ghcr.io/cybermonklabs/legion/envoy@sha256:bb), the measured build's commit " + ciLaneMain +
		" plus head " + ciLaneHead + "'s spacing hook, in a pod of its own, ci-backfill"
	own := "the measured build's own envoy-dispatch (commit " + ciLaneMain + ", image ghcr.io/cybermonklabs/legion/envoy@sha256:aa) in its pod dispatch-5d9c"
	inPod := strings.NewReplacer(`"commit":"`+ciLaneBackfillCommit, `"commit":"`+ciLaneMain, "envoy@sha256:bb", "envoy@sha256:aa", `"pod":"ci-backfill"`, `"pod":"dispatch-5d9c"`,
		`,"head":"`+ciLaneHead+`"`, "").Replace(ciLaneBackfillJSON)
	for _, c := range []struct{ backfill, build string }{{ciLaneBackfillJSON, fromBackfill}, {inPod, own}} {
		m := line(switched + c.backfill + `,` + ciLaneWindowServing + `}`)
		want := "serving at the window (2026-12-24T10:30:00Z); the run switched it (" + why + "): suspended the copy's activation at generation 4, " +
			"activated generation 5, ran the full backfill from 2026-12-24T09:12:00Z to 2026-12-24T10:02:30Z (50m30s, counted in run.ready_to_start_hours) with " + c.build + ", " +
			"each installation's calls at least 50ms apart against the GitHub fake's core rate limit of 250000 (15000 again after it), " +
			"which wrote 1234 heads of the 1300 it listed (5678 objects published), and served it"
		if m.Gated || m.State != measurePass || m.Reason != want || m.Value == nil || *m.Value != 1234 || m.Unit != unitCount {
			t.Errorf("from a run that switched the lane the line is %+v, want reported, its value the 1234 heads written: %q", m, want)
		}
	}
	for _, c := range []struct{ raw, want string }{
		{`{"copied":{"generation":3,"op":"activate","serving":false},"switched":false,"window":{"at":"2026-12-24T10:30:00Z","mode":"legacy","check_runs":false}}`,
			"legacy at the window (2026-12-24T10:30:00Z); the run did not switch it: the copy's latest control as restored is generation 3 (activate), serving false"},
		{`{"copied":null,"switched":false,"window":{"at":"2026-12-24T10:30:00Z","mode":"legacy","check_runs":null}}`,
			"legacy at the window (2026-12-24T10:30:00Z); the run did not switch it: the build holds no CI lane (no ci_lane_serving), so its results routes read GitHub"},
	} {
		if m := line(c.raw); m.Gated || m.State != measurePass || m.Reason != c.want || m.Value != nil {
			t.Errorf("from %s the line is %+v, want reported with no value: %q", c.raw, m, c.want)
		}
	}
	for _, c := range []struct{ raw, want string }{
		{"", ciLaneFile},
		{`{"copied":null,"switched":false}`, "holds no read of the lane as the window opened"},
		{`{"copied":null,"switched":true,"why":"--ci-lane serve","activated":1,` + ciLaneWindowServing + `}`, "holds no reason, activation or backfill with its start and end"},
		{`{"copied":null,"switched":true,"why":"--ci-lane serve","activated":1,` + strings.Replace(ciLaneBackfillJSON, `"spacing":"50ms",`, "", 1) + `,` + ciLaneWindowServing + `}`,
			"holds no spacing of the backfill's calls or no core rate limit the GitHub fake answered during and after it"},
		{`{"copied":null,"switched":true,"why":"--ci-lane serve","activated":1,` + strings.Replace(ciLaneBackfillJSON, `"fake_core_limit":250000,`, "", 1) + `,` + ciLaneWindowServing + `}`,
			"holds no spacing of the backfill's calls or no core rate limit the GitHub fake answered during and after it"},
		{`{"copied":null,"switched":true,"why":"--ci-lane serve","activated":1,` + strings.Replace(ciLaneBackfillJSON, `"pod":"ci-backfill",`, "", 1) + `,` + ciLaneWindowServing + `}`,
			"names no commit, image or pod of the backfill's envoy-dispatch, or no commit of the measured build"},
		{`{"copied":null,"switched":true,"why":"--ci-lane serve","activated":1,` + strings.Replace(ciLaneBackfillJSON, `,"head":"`+ciLaneHead+`"`, "", 1) + `,` + ciLaneWindowServing + `}`,
			"names no head whose spacing hook that commit carries"},
		{`{"copied":null,"switched":false,"window":{"at":"2026-12-24T10:30:00Z","mode":"event"}}`, `"event", neither legacy nor serving`},
	} {
		if m := line(c.raw); m.Gated || m.State != measureUnmeasured || !strings.Contains(m.Reason, c.want) {
			t.Errorf("from %q the line is %+v, want reported unmeasured saying %q", c.raw, m, c.want)
		}
	}
}

// TestTheCILaneLineFailsAWindowModeTheSetupDidNotChoose: a run whose setup switched the lane to
// serving and whose window read legacy, or whose setup left it legacy and whose window read serving,
// measured another mode than it set up, so the line fails and the verdict names it.
func TestTheCILaneLineFailsAWindowModeTheSetupDidNotChoose(t *testing.T) {
	t.Parallel()
	dir := ciLaneFixture(t)
	for _, c := range []struct{ raw, want string }{
		{`{"copied":{"generation":2,"op":"suspend","serving":false},"switched":true,"why":"--ci-lane serve","activated":3,` + ciLaneBackfillJSON +
			`,"window":{"at":"2026-12-24T10:30:00Z","mode":"legacy","check_runs":true}}`,
			"legacy at the window (2026-12-24T10:30:00Z), and the run's setup left the lane serving (switched true): the window measured another mode than the run set up"},
		{`{"copied":{"generation":2,"op":"suspend","serving":false},"switched":false,` + ciLaneWindowServing + `}`,
			"serving at the window (2026-12-24T10:30:00Z), and the run's setup left the lane legacy (switched false): the window measured another mode than the run set up"},
	} {
		m, named := ciLaneLine(t, dir, c.raw)
		if !m.Gated || m.State != measureFail || m.Reason != c.want || !slices.Contains(named, measureCILaneMode) {
			t.Errorf("from %s the line is %+v (verdict naming %v), want failed and gated, the verdict naming it: %q", c.raw, m, named, c.want)
		}
	}
}

func TestUnreadEvidenceProducesNamedLines(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		part, file, id, raw string
	}{
		{partPodRestarts, podsWindowEndFile, measurePodsRestarts, `{"items":`},
		{partPGStatements, pgStatementsFileName, measureDBLockWaits, `{"statements":[]}`},
		{partProbe, probeFile, "probe.events.leaks", `[]`},
		{partEffects, effectsInputFile, measureEffectsLost, `{"broken":`},
		{partMerges, mergesFile, measureHubMergesUnacked, `{"broken":`},
		{partGitHubFake, githubFakeFile, measureFakeUnhandled, `{"broken":`},
		{partLayout, layoutFileName, "part.layout", `{"broken":`},
		{partRollout, rolloutFileName, "part.rollout", `{}`},
		{partBackground, backgroundStartFile, "part.background", `{"phase":"start","multiple":1,"loops":[]}`},
		{partWebhooks, webhooksFile, "part.webhooks", `{}`},
		{partRollout, rolloutFileName, "part.rollout", `{"broken":`},
		{partBackground, backgroundStartFile, "part.background", `{"broken":`},
		{partPhase, prewindowFile, "part.phase", `{"broken":`},
		{partWebhooks, webhooksFile, "part.webhooks", `{"broken":`},
		{partStandIns, standInsFileName, "part.stand_ins", `{"broken":`},
		{partBusStream, busStreamFile, measureBusStream, `{"broken":`},
		{partBusStream, busStreamFile, measureBusStream, `{"state":{"messages":4}}`},
		{partCILane, ciLaneFile, measureCILaneMode, `{"broken":`},
	} {
		t.Run(c.part, func(t *testing.T) {
			dir := judgeInputFixture(t)
			if err := os.WriteFile(filepath.Join(dir, c.file), []byte(c.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			writeJudgeStepJSON(t, dir, summaryFileName, summary{Parts: []string{c.part}})
			readAssembledInput(t, dir)
			in, _, err := readJudgeInput(dir)
			if err != nil {
				t.Fatal(err)
			}
			m := measureByID(t, runJudgeMeasures(in), c.id)
			if m.State != measureUnmeasured || !strings.Contains(m.Reason, c.file) {
				t.Errorf("%s from %s is %+v, want unmeasured naming the unread file", c.id, c.file, m)
			}
		})
	}
}

func TestAnUnreadStandInDoesNotHideOtherStandIns(t *testing.T) {
	t.Parallel()
	for _, broken := range []string{
		`"not a stand-in"`,
		`{"answer_time":"fallback","latency":"1s","why":"no sample","served":{"alive":true,"answered":5,"refused":0}}`,
		`{"answer_time":"fallback","latency":"1s","why":"no sample","served":{"alive":true,"answered":"five","refused":0,"abandoned":0,"failed_publishes":0}}`,
	} {
		dir := judgeInputFixture(t)
		raw := `{"unread":` + broken + `,"other":{"answer_time":"fallback","latency":"1s","why":"no sample","served":{"alive":true,"answered":5,"refused":0,"abandoned":0,"failed_publishes":0}}}`
		if err := os.WriteFile(filepath.Join(dir, standInsFileName), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		j := readAssembledInput(t, dir)
		ms := standInMeasures(judgeInput{StandIns: j.StandIns})
		if m := measureByID(t, ms, "standin.unread.served"); m.State != measureUnmeasured {
			t.Errorf("the unread stand-in is %+v, want unmeasured", m)
		}
		if m := measureByID(t, ms, "standin.other.served"); m.State != measurePass {
			t.Errorf("the other stand-in is %+v, want pass", m)
		}
	}
}

// TestTheClientsLiveLinesSitBesideTheServersWithOnlyTheClientsP99Gated: the judge reports the
// server's live delivery p50, p95 and p99 on each path, the p95 interpolated in the bucket of its
// slowest tenth, then the client's p50, p95 and p99 in seconds from the mix record's client time,
// with the offset of Postgres's clock in their reason, or that it was not read, in that order in
// REPORT.md. Only live.client.p99 is gated: a record with no fresh frame leaves the client lines
// unmeasured, and the exit names live.client.p99 alone of them. A run with no mix record has no
// client line.
func TestTheClientsLiveLinesSitBesideTheServersWithOnlyTheClientsP99Gated(t *testing.T) {
	t.Parallel()
	delta := map[string]float64{}
	histObs(delta, liveDeliveryMetric, map[string]string{"path": string(events.DeliveredSocket)}, append(slices.Repeat([]float64{0.04}, 90), slices.Repeat([]float64{0.09}, 10)...)...)
	histObs(delta, liveDeliveryMetric, map[string]string{"path": string(events.DeliveredBus)}, append(slices.Repeat([]float64{0.18}, 90), slices.Repeat([]float64{0.45}, 10)...)...)
	clientIDs := []string{"live.client.p50", "live.client.p95", "live.client.p99"}
	times := stat{N: 4, P50: 20, P90: 30, P95: 30, P99: 40, Max: 40}
	ahead, bound := 0.0012, 0.0004
	ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta},
		LiveClient: &liveClientFrames{MsFromCreatedAt: times, PGClock: pgClockOffset{AheadS: &ahead, BoundS: &bound}}})
	for id, want := range map[string]float64{"live.socket.p95": 0.0875, "live.socket.p99": 0.0975, "live.bus.p95": 0.45, "live.bus.p99": 0.49,
		"live.client.p50": 0.02, "live.client.p95": 0.03, "live.client.p99": 0.04} {
		if m := measureByID(t, ms, id); m.Gated != (id == "live.client.p99") || m.State != measurePass || m.Unit != unitSeconds || m.Value == nil || math.Abs(*m.Value-want) > 1e-9 {
			t.Errorf("%s is %+v (value %v), want a pass at %g s, gated only if it is live.client.p99", id, m, shown(m.Value), want)
		}
	}
	for _, id := range clientIDs {
		reason := measureByID(t, ms, id).Reason
		for _, says := range []string{"4 frames", "fresh or replayed after a reconnect", "starts at the commit", "Postgres's clock was 0.0012 s ± 0.0004 s ahead of the runner's"} {
			if !strings.Contains(reason, says) {
				t.Errorf("%s's reason %q does not say %q", id, reason, says)
			}
		}
	}
	var rows []string
	for line := range strings.Lines(renderReportMarkdown(report{Measures: ms})) {
		if id, _, ok := strings.Cut(strings.TrimPrefix(line, "| "), " |"); ok && strings.HasPrefix(id, "live.") {
			rows = append(rows, id)
		}
	}
	if want := []string{measureLiveUnstamped, "live.socket.p50", "live.socket.p95", "live.socket.p99", "live.bus.p50", "live.bus.p95", "live.bus.p99",
		"live.client.p50", "live.client.p95", "live.client.p99"}; !slices.Equal(rows, want) {
		t.Errorf("REPORT.md's live lines are %q, want %q", rows, want)
	}

	behind := -ahead
	ms = runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta},
		LiveClient: &liveClientFrames{MsFromCreatedAt: times, PGClock: pgClockOffset{AheadS: &behind, BoundS: &bound}}})
	if m := measureByID(t, ms, clientIDs[0]); !strings.Contains(m.Reason, "Postgres's clock was 0.0012 s ± 0.0004 s behind the runner's") {
		t.Errorf("with Postgres's clock behind, %s's reason is %q", m.ID, m.Reason)
	}
	ms = runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta},
		LiveClient: &liveClientFrames{MsFromCreatedAt: times, PGClock: pgClockOffset{Error: "connect: connection refused"}}})
	if m := measureByID(t, ms, clientIDs[0]); m.State != measurePass || !strings.Contains(m.Reason, "Postgres's clock was not read: connect: connection refused") {
		t.Errorf("with the clock unread, %s is %s with the reason %q, want a pass saying the clock was not read and why", m.ID, m.State, m.Reason)
	}

	unmeasured := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, LiveClient: &liveClientFrames{}})
	for _, id := range clientIDs {
		if m := measureByID(t, unmeasured, id); m.Gated != (id == "live.client.p99") || m.State != measureUnmeasured || m.Value != nil || m.Reason == "" {
			t.Errorf("with no fresh frame %s is %+v, want unmeasured with a reason, gated only if it is live.client.p99", id, m)
		}
	}
	if _, named := reportExit(unmeasured); !slices.Contains(named, "live.client.p99") || slices.Contains(named, "live.client.p50") || slices.Contains(named, "live.client.p95") {
		t.Errorf("with no fresh frame the exit names %q, want live.client.p99 and neither the client's p50 nor its p95", named)
	}
	if hasMeasure(runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}}), clientIDs[0]) {
		t.Errorf("a run with no mix record has a line %s", clientIDs[0])
	}
}

// TestJudgeInputCarriesTheClientsLiveTimeFromTheMixRecord: judge-input copies summary.json's mix
// frames' client time and clock offset into judge-input.json, from which the judge reports them.
func TestJudgeInputCarriesTheClientsLiveTimeFromTheMixRecord(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	times := stat{N: 4, P50: 20, P90: 30, P95: 30, P99: 40, Max: 40}
	ahead, bound := 0.0012, 0.0004
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned},
		Frames: mixFrames{Client: liveClientFrames{MsFromCreatedAt: times, PGClock: pgClockOffset{AheadS: &ahead, BoundS: &bound}}}}})
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c := in.LiveClient; c == nil || c.MsFromCreatedAt != times || c.PGClock.AheadS == nil || *c.PGClock.AheadS != ahead || c.PGClock.BoundS == nil || *c.PGClock.BoundS != bound {
		t.Fatalf("the judge's input holds the client time %+v, want summary.json's %+v with the clock %g s ± %g s", c, times, ahead, bound)
	}
	if v := measureValueOf(t, runJudgeMeasures(in), "live.client.p99"); math.Abs(v-0.04) > 1e-9 {
		t.Errorf("live.client.p99 is %g s, want the record's 40 ms", v)
	}
}

// TestARunWhoseGatedLinesPassExitsZeroWithoutTheReportedSeries: a run on main with no hub,
// results, GitHub budget or deploy-lock series and no server live delivery, whose gated lines all pass,
// exits 0, and REPORT.md has no failed line, whether its process wrote a final metrics line or ran
// without DISPATCH_FINAL_METRICS_LOG and wrote none, its window then ending at its last scrape. The
// lines of the series it lacks are reported and unmeasured; the copy's open checks, from
// copy.json's own counts, stay gated and pass.
func TestARunWhoseGatedLinesPassExitsZeroWithoutTheReportedSeries(t *testing.T) {
	t.Parallel()
	final := map[string]float64{}
	httpObs(final, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 1000)...)
	first := issueReadScrape(0, 0)
	first.Declared = []string{httpDurationMetric, liveDeliveryMetric}
	procs, err := readEnvoyProcesses(finalSettingStep(t, judgeProcessRecord{Scrapes: []processScrape{
		first, issueReadScrape(1, 400), issueReadScrape(2, 1000), issueReadScrape(3, 1000)}}, finalSettingListing("dispatch-a", "")))
	if err != nil {
		t.Fatal(err)
	}
	lastScrape := sampleWindow(winStart, winStart.Add(2*judgeScrapeInterval), procs, judgeScrapeInterval)
	if lastScrape.Unmeasured || len(lastScrape.ScrapeEnds) != 1 {
		t.Errorf("the window of a process run without the final metrics setting is unmeasured %t (%s) with scrape ends %+v, want measured to its last scrape",
			lastScrape.Unmeasured, lastScrape.Reason, lastScrape.ScrapeEnds)
	}
	client := liveClientFrames{MsFromCreatedAt: stat{N: 10, P50: 50, P90: 90, P95: 95, P99: 99, Max: 100}}
	for name, window := range map[string]windowSeries{"a final metrics line": {Delta: final}, "no final metrics line and no setting": lastScrape} {
		ms := runJudgeMeasures(judgeInput{Window: window, Families: []routeClass{{familyIssueRead, kindRead}},
			CPU: &cloudsqlCPUFile{UtilizationP95: 0.3, UtilizationMax: 0.4, Samples: 60}, CPUMinutesExpected: 60, Restarts: &podRestarts{},
			ResultsMix: true, DeployMix: true, Copy: openChecks(10, 120, 1200), GitHubFake: &githubFakeWindow{Error: "connection refused"},
			LiveClient: &client})
		if code, named := reportExit(ms); code != exitAllPass {
			t.Errorf("%s: the run exits %d naming %v, want 0", name, code, named)
		}
		for _, id := range []string{measureResultsP95, measureResultsPerRead, measureFakeUnhandled, measureDeployP95, measureDeployLockWait,
			liveP99ID(events.DeliveredSocket), liveP99ID(events.DeliveredBus)} {
			if m := measureByID(t, ms, id); m.Gated || m.State != measureUnmeasured {
				t.Errorf("%s: %s is %s (gated %t), want reported unmeasured", name, id, m.State, m.Gated)
			}
		}
		for _, id := range []string{measureDeployOpenChecks, "live.client.p99", "family.issue-read.read.p95"} {
			if m := measureByID(t, ms, id); !m.Gated || m.State != measurePass {
				t.Errorf("%s: %s is %s (gated %t), want a gated pass", name, id, m.State, m.Gated)
			}
		}
		for line := range strings.Lines(renderReportMarkdown(report{Measures: ms})) {
			if cells := strings.Split(line, " | "); len(cells) > 1 && strings.HasPrefix(cells[1], string(measureFail)) {
				t.Errorf("%s: REPORT.md has a failed line: %s", name, line)
			}
		}
	}
}

func servedScrapes(t *testing.T, declared []string, series map[string]float64) windowSeries {
	t.Helper()
	b, err := json.Marshal(map[string]any{"Declared": declared, "Series": series})
	if err != nil {
		t.Fatal(err)
	}
	var scrapes []processScrape
	for i := range 3 {
		var s processScrape
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		s.At = winStart.Add(time.Duration(i) * judgeScrapeInterval)
		s.CompletedAt = s.At
		scrapes = append(scrapes, s)
	}
	return sampleWindow(winStart, winStart.Add(2*judgeScrapeInterval), []dispatchProcess{{Address: "10.0.0.1:8766", Pod: "dispatch-a", Scrapes: scrapes}}, judgeScrapeInterval)
}

// TestTheClientsLiveTimeNeverPassesAloneOnABuildWithoutTheServersOwn: where no scrape holds the
// server's live delivery series, a client time over the limit fails, and one within it is not
// decided: the line keeps its value, says why, and the exit names it. Where the build serves the
// series, even one with no delivery yet, a time within the limit passes.
func TestTheClientsLiveTimeNeverPassesAloneOnABuildWithoutTheServersOwn(t *testing.T) {
	t.Parallel()
	http := map[string]float64{}
	httpObs(http, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	delivered := maps.Clone(http)
	histObs(delivered, liveDeliveryMetric, map[string]string{"path": string(events.DeliveredSocket)}, 0.04)
	const undecided = "the client's time is within the limit, and it is not yet compared with the server's own time, which "
	for _, c := range []struct {
		name     string
		declared []string
		series   map[string]float64
		p99Ms    float64
		want     measureState
		says     string
	}{
		{"not served, over the limit", []string{httpDurationMetric}, http, 1200, measureFail, ""},
		{"not served, within the limit", []string{httpDurationMetric}, http, 40, measureUnmeasured, undecided + "this build does not serve"},
		{"no # TYPE lines kept, within the limit", nil, http, 40, measureUnmeasured, undecided + "no scrape of a Dispatch process holds"},
		{"served with no delivery, within the limit", []string{httpDurationMetric, liveDeliveryMetric}, http, 40, measurePass, ""},
		{"served, within the limit", nil, delivered, 40, measurePass, ""},
		{"served, over the limit", nil, delivered, 1200, measureFail, ""},
	} {
		ms := runJudgeMeasures(judgeInput{Window: servedScrapes(t, c.declared, c.series),
			LiveClient: &liveClientFrames{MsFromCreatedAt: stat{N: 10, P50: 20, P95: 30, P99: c.p99Ms}}})
		m := measureByID(t, ms, "live.client.p99")
		if m.State != c.want || !m.Gated || m.Value == nil || *m.Value != c.p99Ms/1000 {
			t.Errorf("%s: live.client.p99 is %s (gated %t, value %v), want a gated %s that keeps %g s", c.name, m.State, m.Gated, shown(m.Value), c.want, c.p99Ms/1000)
		}
		if !strings.Contains(m.Reason, c.says) || strings.Contains(m.Reason, undecided) != (c.says != "") || !strings.Contains(m.Reason, "10 frames") {
			t.Errorf("%s: the reason is %q, want %q beside the frames counted", c.name, m.Reason, c.says)
		}
		if _, named := reportExit(ms); slices.Contains(named, "live.client.p99") != (c.want != measurePass) {
			t.Errorf("%s: the exit names %q", c.name, named)
		}
	}
}

// TestTheReportListsTheSeriesTheBuildLacks: a series that the judge reads and no process declares
// is named with what cannot be told without it. One declared with no sample is not, nor is one with
// a sample. Scrapes that kept no # TYPE lines cannot tell a quiet series from one not served, so
// they say so, and say nothing of the series they never kept.
func TestTheReportListsTheSeriesTheBuildLacks(t *testing.T) {
	t.Parallel()
	const waits, queued = "envoy_dispatch_db_pool_acquire_seconds", "dispatch_http_queued"
	series := map[string]float64{poolInUseGauge + `{pool="shared"}`: 3}
	lines := func(declared []string) string {
		in := judgeInput{Window: servedScrapes(t, declared, series)}
		md := renderReportMarkdown(judgeReport(in, reportRun{}, nil))
		_, section, _ := strings.Cut(md, "\n## Series this build lacks\n")
		section, _, _ = strings.Cut(section, "\n## ")
		return section
	}

	lacking := lines([]string{poolInUseGauge, liveDeliveryMetric})
	wantLines(t, lacking, "| `"+waits+"` | not served | how long a request waited for a database connection, by pool and by role |", "| `"+queued+"` | not served |")
	for _, held := range []string{liveDeliveryMetric, poolInUseGauge} {
		if strings.Contains(lacking, "`"+held+"`") {
			t.Errorf("%s is served and listed as lacking:\n%s", held, lacking)
		}
	}
	if present := lines([]string{poolInUseGauge, waits, queued}); strings.Contains(present, "`"+waits+"`") || strings.Contains(present, "`"+queued+"`") {
		t.Errorf("served series listed as lacking:\n%s", present)
	}

	unsure := lines(nil)
	wantLines(t, unsure, "| `"+waits+"` | no line in any scrape |", "may be served and have had no sample")
	if strings.Contains(unsure, "not served") || strings.Contains(unsure, "`"+queued+"`") {
		t.Errorf("scrapes with no # TYPE lines decide what the build serves:\n%s", unsure)
	}
}
