package mergebot_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type unansweredBoundRun struct {
	mergebot.StagingReads
	answer []mergebot.StagingRun
	reads  atomic.Int64
}

func (u *unansweredBoundRun) EventRun(context.Context, string, string, string, int64) ([]mergebot.StagingRun, error) {
	u.reads.Add(1)
	return slices.Clone(u.answer), nil
}

// A bound GitHub staging run that the read answers with no error and without the run (GitHub's
// listing at the commit, which the bot filters, can hold no run for one bot while another reads
// it) is the pass's own failed read of the run for 31 minutes (StagingStallAfter and
// BuildReadStampEvery, as a good read can come up to a minute after the last stamp) after its last
// evidence: the later of the last good read any bot stamped (StagingPush.BuildReadAt) and its stored
// completion. In that window the staging waits, also 6 hours 31 minutes after the send, past the
// send's test limit, and no work is lost. A completion stored 30 minutes 30 seconds ago with no
// verdict ends the staging stalled, as any completed run with no verdict for StagingStallAfter does,
// and the run is not lost as the work "start". The controls: 32 minutes after the last good read, or
// after the stored completion, the run is lost as the work "start" past StagingRunGrace, as before,
// and the push runs again as an outside cancel's.
func TestStagingBoundRunGitHubDoesNotAnswerWaitsWithin30MinutesOfItsLastEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sent, read, completed string
		answer                      []mergebot.StagingRun
		cancel, stalled             bool
	}{
		{name: "a_good_read_10_minutes_ago", sent: "20 minutes", read: "10 minutes"},
		{name: "a_good_read_10_minutes_ago_past_the_sends_test_limit", sent: "6 hours 31 minutes", read: "10 minutes"},
		{name: "a_good_read_10_minutes_ago_and_the_run_on_another_ref", sent: "20 minutes", read: "10 minutes",
			answer: []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 100, Attempt: 1}, Branch: "scratch/another-ref"}}},
		{name: "a_completion_stored_10_minutes_ago", sent: "50 minutes", read: "40 minutes", completed: "10 minutes"},
		{name: "a_good_read_30_minutes_30_seconds_ago", sent: "40 minutes", read: "30 minutes 30 seconds"},
		{name: "a_completion_stored_30_minutes_30_seconds_ago", sent: "50 minutes", read: "40 minutes", completed: "30 minutes 30 seconds", stalled: true},
		{name: "control_a_good_read_32_minutes_ago", sent: "40 minutes", read: "32 minutes", cancel: true},
		{name: "control_a_completion_stored_32_minutes_ago", sent: "50 minutes", read: "40 minutes", completed: "32 minutes", cancel: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
			r.step(t)
			s := r.first(t)
			if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || s.Pushes[0].BuildReadAt.IsZero() {
				t.Fatalf("UNKNOWN: the push did not bind its running run with a good read, so the row tests nothing: %+v", s)
			}
			if row.completed != "" {
				if ok, err := r.s.RecordStagingCompletion(t.Context(), stagingRepo, s.ID, 1, 100); err != nil || !ok {
					t.Fatalf("UNKNOWN: the run's completion was not stored: %t, %v", ok, err)
				}
				r.g.jobs[100] = greenStagingJobs()
				if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-$2::interval where staging=$1 and n=1`, s.ID, row.completed); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-$2::interval, build_read_at=now()-$3::interval where staging=$1 and n=1`,
				s.ID, row.sent, row.read); err != nil {
				t.Fatal(err)
			}
			r.g.noRuns = true
			reads := &unansweredBoundRun{StagingReads: r.g, answer: row.answer}
			r.b.StagingGitHub = reads
			r.step(t)
			if reads.reads.Load() == 0 {
				t.Fatalf("UNKNOWN: the bot did not read the bound run, so the row tests nothing; logs %s", r.logs.String())
			}
			got := r.first(t)
			if row.cancel {
				if got.Verdict != "" || len(got.Pushes) != 2 || !slices.Equal(got.Pushes[0].Cancelled, []string{"start"}) ||
					got.Pushes[1].Reason != mergebot.PushOutsideCancel || !maps.Equal(got.Cancels, map[string]int{"start": 1}) {
					t.Fatalf("a bound run that GitHub did not answer, %s, was not lost as the work start with its push run again: cancels %v, pushes %+v, verdict %q; logs %s",
						strings.ReplaceAll(row.name, "_", " "), got.Cancels, got.Pushes, got.Verdict, r.logs.String())
				}
				return
			}
			if row.stalled {
				if got.Verdict != mergebot.StagingStalled || len(got.Pushes) != 1 || len(got.Pushes[0].Cancelled) != 0 || len(got.Cancels) != 0 ||
					!strings.Contains(r.logs.String(), "GitHub answered no staging run 100") {
					t.Fatalf("a bound run that GitHub did not answer, %s, was lost or did not end stalled: cancels %v, pushes %+v, verdict %q; logs %s",
						strings.ReplaceAll(row.name, "_", " "), got.Cancels, got.Pushes, got.Verdict, r.logs.String())
				}
				return
			}
			if got.Verdict != "" || !got.EndedAt.IsZero() || len(got.Pushes) != 1 || len(got.Pushes[0].Cancelled) != 0 || len(got.Cancels) != 0 {
				t.Fatalf("a bound run that GitHub did not answer, %s, was cancelled or ended; want the staging to wait: cancels %v, pushes %+v, verdict %q; logs %s",
					strings.ReplaceAll(row.name, "_", " "), got.Cancels, got.Pushes, got.Verdict, r.logs.String())
			}
			if !strings.Contains(r.logs.String(), "GitHub answered no staging run 100") {
				t.Fatalf("the pass did not report the bound run as unread; logs %s", r.logs.String())
			}
		})
	}
}

type peerReadsBoundRun struct {
	mergebot.StagingReads
	peer  func()
	reads atomic.Int64
}

func (p *peerReadsBoundRun) EventRun(context.Context, string, string, string, int64) ([]mergebot.StagingRun, error) {
	if p.reads.Add(1) == 1 {
		p.peer()
	}
	return nil, nil
}

// A bot that read the push 40 minutes after its last evidence, and then, while it waits on GitHub,
// another bot stamps a good read of the bound run or stores its completion, does not lose the run
// as the work "start" on GitHub's answer without it: the store refuses that first lost work of a
// bound run under the staging's row while the push's stamp or completion is within 31 minutes, so
// the staging waits with no lost work and one push.
func TestStagingBoundRunThatAnotherBotReadsWhileGitHubDoesNotAnswerIsNotLost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, peer string }{
		{"another_bot_stamps_a_good_read", `update merge_bot_staging_pushes set build_read_at=now() where staging=$1 and n=1`},
		{"another_bot_stores_the_completion", `update merge_bot_staging_pushes set completed_at=now() where staging=$1 and n=1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
			r.step(t)
			s := r.first(t)
			if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || s.Pushes[0].BuildReadAt.IsZero() {
				t.Fatalf("UNKNOWN: the push did not bind its running run with a good read, so the row tests nothing: %+v", s)
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '50 minutes', build_read_at=now()-interval '40 minutes' where staging=$1 and n=1`, s.ID); err != nil {
				t.Fatal(err)
			}
			r.g.noRuns = true
			reads := &peerReadsBoundRun{StagingReads: r.g, peer: func() {
				if _, err := r.p.Exec(context.Background(), row.peer, s.ID); err != nil {
					t.Error(err)
				}
			}}
			r.b.StagingGitHub = reads
			r.step(t)
			if reads.reads.Load() == 0 {
				t.Fatalf("UNKNOWN: the bot did not read the bound run, so the row tests nothing; logs %s", r.logs.String())
			}
			got := r.first(t)
			if got.Verdict != "" || !got.EndedAt.IsZero() || len(got.Pushes) != 1 || len(got.Pushes[0].Cancelled) != 0 || len(got.Cancels) != 0 {
				t.Fatalf("the bound run, %s while the bot waited on GitHub, was lost or ended; want the staging to wait: cancels %v, pushes %+v, verdict %q; logs %s",
					strings.ReplaceAll(row.name, "_", " "), got.Cancels, got.Pushes, got.Verdict, r.logs.String())
			}
		})
	}
}

// A cancelled job of the bound run that GitHub names "start" is lost work like any other: the bot,
// which has just read the run with a good read, stores it and pushes the commit again. The store's
// refusal of a first lost work "start" within 31 minutes of a good read holds only where GitHub's
// answer holds no run of the bound id, which the bot tells the store, and not by the work's name.
func TestStagingBoundRunWhoseJobNamedStartIsCancelledRunsAgain(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || s.Pushes[0].BuildReadAt.IsZero() {
		t.Fatalf("UNKNOWN: the push did not bind its running run with a good read, so the test reads nothing: %+v", s)
	}
	r.g.jobs[100] = []mergebot.RunJob{{Name: "start", Status: "completed", Conclusion: "cancelled"}, {Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	if got := r.first(t); got.Verdict != "" || len(got.Pushes) != 2 || !slices.Equal(got.Pushes[0].Cancelled, []string{"start"}) ||
		got.Pushes[1].Reason != mergebot.PushOutsideCancel || !maps.Equal(got.Cancels, map[string]int{"start": 1}) {
		t.Fatalf("a bound run whose job named start was cancelled, with a good read a moment ago, did not run again: cancels %v, pushes %+v, verdict %q; logs %s",
			got.Cancels, got.Pushes, got.Verdict, r.logs.String())
	}
}

// The control: a push whose run GitHub never listed, so none is bound, is lost as the work "start"
// once StagingRunGrace has passed after its send, and the push runs again as an outside cancel's.
func TestStagingUnboundPushWithNoRunIsLostAsStartAfterTheGrace(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Pushes[0].Run != 0 || len(s.Cancels) != 0 {
		t.Fatalf("UNKNOWN: the push was not sent unbound, or was lost within the grace: %+v", s)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes' where staging=$1 and n=1`, s.ID); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if got := r.first(t); got.Verdict != "" || len(got.Pushes) != 2 || got.Pushes[1].Reason != mergebot.PushOutsideCancel ||
		!maps.Equal(got.Cancels, map[string]int{"start": 1}) {
		t.Fatalf("an unbound push with no run 11 minutes after its send was not lost as the work start: %+v; logs %s", got, r.logs.String())
	}
}
