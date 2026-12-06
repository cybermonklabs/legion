package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCIRequestedJudgeRejectsStaleAndForeignAnswers(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	head := crOwner + "." + crRepo + ".pr42." + crHeadSHA(42)
	const stream int64 = 123456
	const episode uint64 = 7
	kv := []crKVEntry{
		{Rev: 10, T: at, Kind: crKeyVerify, Key: "verify." + head, Op: "put", Generation: episode},
		{Rev: 20, T: at.Add(2 * time.Minute), Kind: crKeyVerify, Key: "verify." + head, Op: "put", Generation: episode},
		// V0 was read before the rewrite; writing it now answers nothing current.
		{Rev: 21, T: at.Add(130 * time.Second), Kind: crKeyRecord, Key: head, Op: "put", Rec: &crRecordSummary{VerifiedRev: 10, VerifiedStream: stream, ClaimGeneration: episode}},
		// A revision from another stream is not comparable to revision 20.
		{Rev: 22, T: at.Add(140 * time.Second), Kind: crKeyRecord, Key: head, Op: "put", Rec: &crRecordSummary{VerifiedRev: 20, VerifiedStream: stream + 1, ClaimGeneration: episode}},
		// Nor does a stamp authorize another claim generation.
		{Rev: 23, T: at.Add(150 * time.Second), Kind: crKeyRecord, Key: head, Op: "put", Rec: &crRecordSummary{VerifiedRev: 21, VerifiedStream: stream, ClaimGeneration: episode + 1}},
		{Rev: 24, T: at.Add(160 * time.Second), Kind: crKeyRecord, Key: head, Op: "put", Rec: &crRecordSummary{VerifiedRev: 22, VerifiedStream: stream, ClaimGeneration: episode}},
	}
	logs := []crLogLine{{T: at.Add(161 * time.Second), Message: "checks settlement published", Fields: map[string]string{
		"owner": crOwner, "repo": crRepo, "number": "42", "sha": crHeadSHA(42), "generation": "7", "verify_request": "20",
	}}}
	notes := []crNotification{{T: at.Add(161 * time.Second), DedupeKey: "github.checks." + crOwner + "/" + crRepo + ".pr.42." + crHeadSHA(42) + ".g7"}}
	episodes, problems := crBuildEpisodes(kv, stream, logs, notes, at.Add(20*time.Minute))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	if len(episodes) != 1 {
		t.Fatalf("episodes=%d, want 1", len(episodes))
	}
	e := episodes[0]
	if e.Outcome != "settled" || !e.AcceptedAt.Equal(at.Add(160*time.Second)) {
		t.Fatalf("outcome=%s accepted=%s", e.Outcome, e.AcceptedAt)
	}
	if len(e.Stamps) != 4 {
		t.Fatalf("stamps=%d, want 4", len(e.Stamps))
	}
	for i, stamp := range e.Stamps {
		if stamp.Accepted != (i == 3) {
			t.Fatalf("stamp %d accepted=%t; only the last current-stream/current-claim stamp answers", i, stamp.Accepted)
		}
	}
}

func TestCIRequestedJudgeProtocolBoundaries(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	kill := t0.Add(time.Hour + 250*time.Millisecond)
	end := t0.Add(2 * time.Hour)
	for _, row := range []struct {
		offset time.Duration
		want   string
	}{
		{-time.Nanosecond, "warmup"}, {0, "first-10m"}, {10*time.Minute - time.Nanosecond, "first-10m"},
		{10 * time.Minute, "rest-first-hour"}, {time.Hour, "rest-first-hour"}, {kill.Sub(t0), "10m-after-kill"},
		{kill.Sub(t0) + 10*time.Minute, "rest-second-hour"}, {2 * time.Hour, "drain"},
	} {
		if got := crWindow(t0.Add(row.offset), t0, kill, end); got != row.want {
			t.Errorf("window(%s)=%s, want %s", row.offset, got, row.want)
		}
	}
	if !crWithinBound(t0, t0.Add(10*time.Minute)) {
		t.Error("an answer exactly at the ten-minute bound must count")
	}
	if crWithinBound(t0, t0.Add(10*time.Minute+time.Nanosecond)) {
		t.Error("an answer after the original bound must not count")
	}
	if crWithinBound(t0, time.Time{}) || crWithinBound(t0, t0.Add(-time.Nanosecond)) {
		t.Error("a missing or pre-request answer must not count")
	}
	history := []crHeadEvent{{T: t0, Event: "registered", SHA: "head", UnfinishedRuns: []uint64{1}}, {T: t0.Add(time.Minute), Event: "completed", SHA: "head"}}
	if crFakeSettledBy(history, "head", t0.Add(time.Minute-time.Nanosecond)) {
		t.Error("completion after give-up cannot prove reproduction")
	}
	if !crFakeSettledBy(history, "head", t0.Add(time.Minute)) {
		t.Error("completion at give-up is already settled")
	}
	if crFakeSettledBy(history, "unknown", end) {
		t.Error("an unknown head cannot prove reproduction")
	}
}

func TestCIRequestedReadRequiresObservationsBeforeDelete(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	sha := crHeadSHA(42)
	head := crOwner + "." + crRepo + ".pr42." + sha
	history := []crHeadEvent{{T: at.Add(-time.Minute), Event: "registered", SHA: sha, Runs: 1, Suites: 1, UnfinishedRuns: []uint64{1}}, {T: at, Event: "completed", SHA: sha}}
	logs := []crLogLine{{T: at.Add(10 * time.Minute), Message: "ci verify read a held head from GitHub", Fields: map[string]string{"repository": crOwner + "/" + crRepo, "pr": "42", "sha": sha, "request": "10"}}}
	var calls []crGitHubRequest
	for _, route := range []string{crRouteCheckRuns, crRouteCheckSuites, crRouteStatus} {
		calls = append(calls, crGitHubRequest{T: at.Add(time.Second), Done: at.Add(2 * time.Second), SHA: sha, Route: route, Status: 200, Page: 1, PerPage: 100, Objects: 1, Total: 1})
	}
	for _, row := range []struct {
		name       string
		recordRev  uint64
		unfinished bool
		want       string
	}{
		{"observed-before-delete", 11, false, "answered"},
		{"observed-only-after-delete", 13, false, "delete_without_matching_github_observations"},
		{"record-still-running", 11, true, "delete_without_matching_github_observations"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st := &crRecordSummary{Checks: 1, Suites: 1, AllSuccessful: true}
			if row.unfinished {
				st.UnfinishedRuns = []uint64{1}
			}
			kv := []crKVEntry{
				{Rev: 10, T: at, Kind: crKeyRead, Key: "read." + head, Op: "put"},
				{Rev: row.recordRev, T: at.Add(3 * time.Second), Kind: crKeyRecord, Key: head, Op: "put", Rec: st},
				{Rev: 12, T: at.Add(10 * time.Minute), Kind: crKeyRead, Key: "read." + head, Op: "del"},
			}
			reads := crBuildReads(kv, 123, logs, history, calls, at.Add(20*time.Minute))
			if len(reads) != 1 || reads[0].Outcome != row.want {
				t.Fatalf("reads=%+v; want outcome %s", reads, row.want)
			}
		})
	}
}

func TestCIRequestedJudgeCountsActualDistinctHeads(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	kill := t0.Add(time.Hour + 250*time.Millisecond)
	end := t0.Add(2 * time.Hour)
	run := crRunRecord{T0: t0, MeasuredEnd: end, Kill: crKillRecord{SignalAt: kill}}
	run.Options.Inputs.MinimumDistinctVerifyPerHour = 2
	windows := map[string]*crWindowSummary{}
	for _, name := range []string{"warmup", "first-10m", "rest-first-hour", "10m-after-kill", "rest-second-hour", "drain"} {
		windows[name] = &crWindowSummary{Name: name}
	}
	request := func(kind, head, op string, at time.Time) crKVEntry {
		return crKVEntry{Kind: kind, Key: kind + "." + head, Op: op, T: at}
	}
	// A measured head is the canonical repository and head SHA. One commit requested on two pull
	// requests, or with its repository or SHA spelled in another case, is one head; another SHA,
	// even on the same pull request, or the same SHA in another repository, is another head.
	shaA, shaB := crHeadSHA(1), crHeadSHA(2)
	a1, a2 := "owner.repo.pr1."+shaA, "owner.repo.pr2."+shaA
	aUpper, aOther := "Owner.Repo.pr3."+strings.ToUpper(shaA), "other.repo.pr1."+shaA
	b1, bUpper := "owner.repo.pr1."+shaB, "OWNER.REPO.pr1."+strings.ToUpper(shaB)
	c, d := "owner.repo.pr4."+crHeadSHA(3), "owner.repo.pr5."+crHeadSHA(4)
	readOnly, deletedOnly := "owner.repo.pr6."+crHeadSHA(6), "owner.repo.pr7."+crHeadSHA(7)
	kv := []crKVEntry{
		request(crKeyVerify, a1, "put", t0.Add(-time.Minute)),
		request(crKeyVerify, a1, "put", t0),
		request(crKeyVerify, a1, "put", t0.Add(time.Second)),
		request(crKeyVerify, a1, "del", t0.Add(2*time.Minute)),
		request(crKeyVerify, deletedOnly, "del", t0.Add(2*time.Minute)),
		request(crKeyVerify, a2, "put", t0.Add(3*time.Minute)),
		request(crKeyVerify, aUpper, "put", t0.Add(4*time.Minute)),
		request(crKeyVerify, b1, "put", t0.Add(5*time.Minute)),
		request(crKeyVerify, aOther, "put", t0.Add(6*time.Minute)),
		request(crKeyRead, a2, "put", t0.Add(7*time.Minute)),
		{Kind: crKeyRecord, Key: "owner.repo.pr8." + crHeadSHA(8), Op: "put", T: t0.Add(8 * time.Minute)},
		request(crKeyVerify, a1, "put", t0.Add(10*time.Minute)),
		request(crKeyRead, aUpper, "put", t0.Add(20*time.Minute)),
		request(crKeyRead, readOnly, "put", t0.Add(30*time.Minute)),
		request(crKeyVerify, c, "put", t0.Add(time.Hour-time.Nanosecond)),
		request(crKeyVerify, a2, "put", t0.Add(time.Hour)),
		request(crKeyVerify, a1, "put", kill),
		request(crKeyRead, b1, "put", kill.Add(time.Minute)),
		request(crKeyVerify, bUpper, "put", kill.Add(2*time.Minute)),
		request(crKeyVerify, a1, "put", kill.Add(10*time.Minute)),
		request(crKeyVerify, d, "put", end.Add(-time.Nanosecond)),
		request(crKeyVerify, c, "put", end),
		request(crKeyRead, a1, "put", end.Add(time.Minute)),
	}
	hours := crCountActualHeads(kv, &run, windows)
	wantHours := []crHourSummary{
		{Hour: 1, VerifyDistinctHeads: 4, ReadDistinctHeads: 2, MinimumVerify: 2},
		{Hour: 2, VerifyDistinctHeads: 3, ReadDistinctHeads: 1, MinimumVerify: 2},
	}
	if !slices.Equal(hours, wantHours) {
		t.Errorf("distinct actual request heads per hour: got %+v, want %+v", hours, wantHours)
	}
	for name, want := range map[string][2]int{
		"warmup":           {1, 0},
		"first-10m":        {3, 1},
		"rest-first-hour":  {2, 2},
		"10m-after-kill":   {2, 1},
		"rest-second-hour": {2, 0},
		"drain":            {1, 1},
	} {
		w := windows[name]
		if got := [2]int{w.VerifyDistinctHeads, w.ReadDistinctHeads}; got != want {
			t.Errorf("window %s: verify and read distinct heads %v, want %v", name, got, want)
		}
	}
	// The protocol's correlation keeps the pull-request number: the two pull requests' requests
	// still ask about two cistore records.
	if crRecordKeyOf(crKeyVerify+"."+a1) == crRecordKeyOf(crKeyVerify+"."+a2) {
		t.Error("request correlation must keep the pull-request number")
	}
}
