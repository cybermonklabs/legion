package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// windowGitHubReads is what the fake GitHub has answered of the window: its list pages, its reads
// of the merge queue and its direct reads of named pull requests.
type windowGitHubReads struct{ lists, queues, direct int }

func windowGitHubReadsOf(fake *windowTestGitHub) windowGitHubReads {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return windowGitHubReads{lists: fake.listReads, queues: fake.queueReads, direct: fake.directReads}
}

// A repository's complete read happens at its cold start and then once an hour, never at each
// period, while GitHub's events keep the window's state: over the hour after Run's first attempt,
// which reads acme/widgets whole because no complete read of it is recorded, each period's repair
// pass reads no list of open pull requests and no pull request either, since none owes a repair,
// until the attempt an hour after the cold start, the slow reconcile, which reads it whole again
// (windowColdReadPeriods): so no event lost without a trace leaves a pull request's state wrong
// longer than an hour. The repair pass's one fixed read is the merge queue (which also answers the
// default branch and its head, the one repair of a lost push to the base and of a lost queue
// move): one a period. Today's Run reads the repository whole at its first attempt and at each of
// the twelve periods after it. The test logs every request the hour made of GitHub, the figure
// the pull request's body gives.
//
// Fails at the base: 13 list reads in the hour. Fails without the slow reconcile: 1.
func TestARepositorysFullReadsAnHourFallToTheRepairPassBound(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	run := startWindowRun(t, r, nil)
	hour := windowTestStart.Add(time.Hour)
	passes := 1
	for {
		at := run.next(t, "the loop's wait for its next period")
		if at.After(hour) {
			break
		}
		run.clock.Set(at)
		passes++
	}
	if passes != 13 {
		t.Fatalf("control: Run made %d attempts in the hour, want its first and one each of the twelve periods", passes)
	}
	if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: 2, queues: 13}); got != want {
		t.Errorf("over the hour the window read %+v of GitHub, want %+v: the cold start's complete read and the slow reconcile's an hour later, one queue read a period, and no named read since nothing owes one", got, want)
	}
	t.Logf("GitHub requests of the hour, for one repository with nothing owed: %d in all, %+v", fake.requests.Load(), windowGitHubReadsOf(fake))
}

// A window event lost after the listener answered GitHub is caught at the first repair pass after
// the evidence of it, by one read of the pull request it names, never by a read of everything: the
// pass reads no list of open pull requests, and reads #7 alone, once, beside its one queue read.
//
//   - A lost synchronize, the head row having learned of #7's head-7b (a read of it through the
//     App), while the window's facts still hold head-7, as no event moved them.
//   - A lost synchronize no read has learned of: the head row and the facts both hold head-7, and a
//     settlement of #7's checks at head-7b arrives, which no head the window holds explains.
//   - A marker: the body of #7's synchronize was too large for one message, and the window owes the
//     pull request one read for it.
//
// The repair pass comes one period after Run's first attempt, which reads acme/widgets whole as its
// cold start, so a lost event is repaired within one period (WindowReconcileInterval). After the
// read, the facts hold head-7b, and the next period reads #7 no more.
//
// Fails at the base: the period's pass reads the repository's list of open pull requests.
func TestALostEventIsCaughtByTheRepairPassWithinItsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lose func(t *testing.T, r *WindowReconcile)
	}{
		{"a lost synchronize", func(t *testing.T, r *WindowReconcile) {
			if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b",
				HeadRef: "branch-7", BaseRef: "main", State: "open"}); err != nil {
				t.Fatalf("move #7's head row: %v", err)
			}
		}},
		{"a marker", func(t *testing.T, r *WindowReconcile) {
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, windowCI: &windowTestCI{present: true}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			marker := &contracts.Envelope{EventID: "delivery-marker-7", Source: "github", SourceEventID: "delivery-marker-7",
				Topic: contracts.GithubTopicPrefix + "acme.widgets.pr.7", GithubEvent: "pull_request",
				GithubBodyOmitted: &contracts.EnvelopeGithubBodyOmitted{BodyOmitted: "past max_payload", BodyBytes: 2 << 20, Event: "pull_request",
					Action: "synchronize", Delivery: "delivery-marker-7", Repository: "acme/widgets", Number: "7", HeadSha: "head-7b"}}
			if _, err := in.route(t.Context(), nil, marker); err != nil {
				t.Fatalf("route the marker: %v", err)
			}
		}},
		{"a settlement at a head the window does not hold", func(t *testing.T, r *WindowReconcile) {
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, windowCI: &windowTestCI{present: true}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			settlement := &contracts.Envelope{EventID: "settlement-7b", Source: "github", SourceEventID: "settlement-7b",
				Topic:   contracts.GithubTopicPrefix + "acme.widgets.pr.7.checks",
				Payload: `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"head-7b","failed":{"checks":["ci-ok"]}}`}
			if _, err := in.route(t.Context(), nil, settlement); err != nil {
				t.Fatalf("route the settlement: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			run := startWindowRun(t, r, nil)
			second := run.next(t, "the loop's wait after its cold start")
			if got := windowHeadAndDraft(t, t.Context(), r.pool, 7); got != "head=head-7 draft=false" {
				t.Fatalf("control: #7's facts after the cold start = %s, want head-7", got)
			}
			fake.mu.Lock()
			fake.pulls = []map[string]any{windowTestPullAt(7, "main", "head-7b")}
			fake.direct[7] = windowTestPullAt(7, "main", "head-7b")
			fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
			fake.mu.Unlock()
			row.lose(t, r)
			before := windowGitHubReadsOf(fake)

			run.clock.Set(second)
			third := run.next(t, "the loop's wait after the repair pass")
			if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: before.lists, queues: before.queues + 1, direct: before.direct + 1}); got != want {
				t.Errorf("the repair pass read %+v of GitHub in all, want %+v: its one read of the merge queue, one direct read of #7 and no list", got, want)
			}
			if got := windowHeadAndDraft(t, t.Context(), r.pool, 7); got != "head=head-7b draft=false" {
				t.Errorf("#7's facts after the repair pass = %s, want head-7b", got)
			}

			repaired := windowGitHubReadsOf(fake)
			run.clock.Set(third)
			run.next(t, "the loop's wait after the period after the repair")
			if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: repaired.lists, queues: repaired.queues + 1, direct: repaired.direct}); got != want {
				t.Errorf("the period after the repair read %+v of GitHub in all, want %+v: its queue read alone, since nothing owes a read any more", got, want)
			}
		})
	}
}
