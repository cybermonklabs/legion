package delivery

// The independent tester's cases for PR B of INFRA-3663 (test-prB.md at b3f96007): the lock and
// identity cases its report names, kept as merge checks.

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestIndependentSharedPullNumberKeepsBothRows(t *testing.T) {
	t.Parallel()
	for _, forkFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(forkFirst), func(t *testing.T) {
			r := newWriterRig(t, true)
			other := seedHeadIssue(t, r.ctx, r.pool, 5)
			parent := r.serve(writerPull{number: 691, headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue})
			fork := r.serve(writerPull{repo: forkRepo, number: parent.number, headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + other})
			list := []writerPull{parent, fork}
			if forkFirst {
				list = []writerPull{fork, parent}
			}
			r.commitPulls[forkRepo+"@"+parent.sha()] = list
			n, atHead, err := NewAttributor().ReadThroughCommitPulls(r.ctx, r.pool, r.client, events.NewBroker(), forkRepo, parent.sha(), time.Now())
			if err != nil || n != 2 || !atHead {
				t.Fatalf("the fork's commit lists two different pull requests numbered #691; wrote %d, at head %v, error %v", n, atHead, err)
			}
			r.check("parent #691", parent, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, commits: 0})
			r.check("fork #691", fork, writerWant{issue: other, headRepo: forkRepo, headRepoID: writerForkID, commits: 0})
		})
	}
}

func TestIndependentInstalledParentUnknownHeadPreservesCreditUntilARead(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 693, deleted: true, headRef: "popup-fix", title: "Fix " + r.issue, commits: []string{"Dispatch: " + r.issue}})
	r.seed(p, writerSeed{issue: r.issue})
	if err := r.event(p, false); err != nil {
		t.Fatal(err)
	}
	r.check("an installed parent's event with no head or stored identity", p, writerWant{issue: r.issue, incomplete: true, commits: 0})
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("GitHub confirms that the head is gone", p, writerWant{commits: 0})
}

func TestIndependentEitherReadThroughCanAgreeWithItsLockedPredecessor(t *testing.T) {
	t.Parallel()
	for _, first := range []string{forkRepo, parentRepo} {
		t.Run(first, func(t *testing.T) {
			r := newWriterRig(t, true)
			p := r.serve(writerPull{number: 694, headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue})
			r.seed(p, writerSeed{headRepo: forkRepo})
			a := NewAttributor()
			b := events.NewBroker()
			now := time.Now()
			second := forkRepo
			if first == forkRepo {
				second = parentRepo
			}
			// Both reads see the legacy row before either writes it. The first write changes
			// the kept issue that the second read sees at its lock, without changing its verdict.
			x, err := a.ReadCommitPulls(r.ctx, r.pool, r.client, nil, HeadAnswers{}, first, p.sha(), now)
			if err != nil || len(x.Heads) != 1 {
				t.Fatalf("read through %s: %+v, %v", first, x, err)
			}
			y, err := a.ReadCommitPulls(r.ctx, r.pool, r.client, nil, HeadAnswers{}, second, p.sha(), now.Add(time.Second))
			if err != nil || len(y.Heads) != 1 {
				t.Fatalf("read through %s: %+v, %v", second, y, err)
			}
			for i, pulls := range []CommitPulls{x, y} {
				if n, err := StoreCommitPulls(r.ctx, r.pool, b, pulls, nil); err != nil || n != 1 {
					t.Fatalf("write %d: %d, %v", i+1, n, err)
				}
				r.check(fmt.Sprintf("write %d", i+1), p, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, commits: 0})
			}
			if got := r.row(forkRepo, p.number); got.found {
				t.Errorf("the fork gained its own row for the parent's pull request: %+v", got)
			}
		})
	}
}

func TestIndependentChangedNameAloneOvertakesTheEvent(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 695, headRepo: forkRepo, headRef: "legion/" + r.issue})
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue})
	r.overtake(p, func(tx pgx.Tx) {
		setLocked(r, p, writerRenamed, writerForkID, r.issue)(tx)
	}, func(r *writerRig, p writerPull) error { return r.event(p, false) })
	r.check("only the name changed under the lock", p, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, incomplete: true, commits: 0})
}

func TestIndependentStoredPassNeedsIDToKeepATransferredForksIssue(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	withID := writerPull{repo: parentRepo, number: 696, headRef: "legion/" + r.issue}
	withoutID := writerPull{repo: parentRepo, number: 697, headRef: "legion/" + r.issue}
	r.storedPassRow(withID, new(writerStranger), writerSeed{headRepo: writerStranger, headRepoID: writerForkID, issue: r.issue}, nil)
	r.storedPassRow(withoutID, new(writerStranger), writerSeed{headRepo: writerStranger, issue: r.issue}, nil)
	r.storedPass()
	r.storedCredits("the handed-off name needs the kept issue", withID, r.issue, r.issue)
	r.storedCredits("without the stable ID the old issue is not held", withoutID, "", "")
}

func TestIndependentStoredPassRechecksTheGoneForkOverrideUnderLock(t *testing.T) {
	t.Parallel()
	for _, changes := range []bool{false, true} {
		t.Run(fmt.Sprint(changes), func(t *testing.T) {
			r := newWriterRig(t, true)
			const parentIssue = "PAR-1"
			seedProjectRepository(t, r.ctx, r.pool, "PAR", "Parent", parentRepo)
			if _, err := r.pool.Exec(r.ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
				values ('PAR-1', 'PAR', 1, 'Parent issue', 'todo', '{"kind":"system","id":"test"}'::jsonb, 'PAR-1')`); err != nil {
				t.Fatal(err)
			}
			p := writerPull{repo: parentRepo, number: 698, headRef: "popup-fix", title: "Fix " + parentIssue}
			// Before the pass locks the row, this looks like S9. The old delivery spelling
			// is identical in S11, so the locked head row must determine whether title is a source.
			r.storedPassRow(p, new(parentRepo), writerSeed{}, nil)
			r.overtake(p, func(tx pgx.Tx) {
				if changes {
					setLocked(r, p, forkRepo, 0, "")(tx)
				}
			}, func(r *writerRig, _ writerPull) error {
				_, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch)
				return err
			})
			if changes {
				r.storedCredits("under the lock the head is revealed as the fork's", p, "", "")
			} else {
				r.storedCredits("a true base head can use its title", p, parentIssue, parentIssue)
			}
		})
	}
}

func TestIndependentReadOnlySecondAnswerUsesFirstAnswersHeadID(t *testing.T) {
	t.Parallel()
	for _, first := range []string{forkRepo, parentRepo} {
		t.Run(first, func(t *testing.T) {
			r := newWriterRig(t, true)
			p := r.serve(writerPull{number: 699, headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue})
			second := writerRenamed
			if first == forkRepo {
				second = parentRepo
			}
			a := NewAttributor()
			var answers HeadAnswers
			x, err := a.ReadCommitPulls(r.ctx, r.pool, r.client, nil, answers, first, p.sha(), time.Now())
			if err != nil || len(x.Heads) != 1 || !x.Heads[0].AttributionComplete || x.Heads[0].HeadRepoID != writerForkID || creditedTo(x.Heads[0].IssueKey) != r.issue {
				t.Fatalf("first read through %s: %+v, %v", first, x, err)
			}
			answers.Add(x)
			// A second payload on the same PR without the stable ID is not proof that
			// its differently named head is the repository in the first laid answer.
			p.headRepo, p.headID, p.headRef = writerRenamed, 0, "legion/"+writerOmpIssue
			r.serve(p)
			r.mu.Lock()
			r.commitPulls[second+"@"+p.sha()] = []writerPull{p}
			r.mu.Unlock()
			y, err := a.ReadCommitPulls(r.ctx, r.pool, r.client, nil, answers, second, p.sha(), time.Now())
			if err != nil || len(y.Heads) != 1 {
				t.Fatalf("second read through %s: %+v, %v", second, y, err)
			}
			h := y.Heads[0]
			if h.Repo != parentRepo || h.HeadRepo != forkRepo || h.HeadRepoID != writerForkID || h.AttributionComplete || h.CheckedAt != nil {
				t.Errorf("second read through %s answers %+v; want it unread with the first read's head name and ID", second, h)
			}
			if r.row(parentRepo, p.number).found || r.row(forkRepo, p.number).found {
				t.Error("read-only calls wrote a head row")
			}
		})
	}
}

func TestIndependentCompletedMergeWithUnknownForkKeepsTheHeadsCredit(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := writerPull{repo: parentRepo, number: 700, headRef: "legion/" + writerOmpIssue, title: "Fix " + writerOmpIssue}
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue})
	at := time.Now()
	if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set state = 'merged', merged_at = $3 where repo = $1 and number = $2`, p.repo, p.number, at); err != nil {
		t.Fatal(err)
	}
	inputs := attributionInputsFrom(attributionFacts{Repo: p.repo, URL: p.url(), Title: p.title, HeadRef: p.headRef})
	inputs.HeadRepo = new(writerRenamed)
	wrote, err := NewAttributor().storeCompletedPullRequest(r.ctx, r.pool, DeliveryPullRequest{
		Repo: p.repo, Number: p.number, Title: p.title, URL: p.url(), Author: "octocat", CreatedAt: &at, MergedAt: &at, Attribution: &inputs,
	}, &at)
	if err != nil || !wrote {
		t.Fatalf("store the merged pull request: wrote %v: %v", wrote, err)
	}
	r.storedCredits("unknown fork in a completed merge", p, r.issue, r.issue)
	var stale bool
	if err := r.pool.QueryRow(r.ctx, `select attribution_inputs_stale from delivery_pull_requests where repo = $1 and number = $2`, p.repo, p.number).Scan(&stale); err != nil || stale {
		t.Errorf("stored inputs marked stale %v, %v; want fresh", stale, err)
	}
}

func TestIndependentRefreshCannotRestoreTheIssueLostAtItsLock(t *testing.T) {
	t.Parallel()
	for _, changes := range []bool{false, true} {
		t.Run(fmt.Sprint(changes), func(t *testing.T) {
			r := newWriterRig(t, true)
			newCredit := seedHeadIssue(t, r.ctx, r.pool, 5)
			p := r.serve(writerPull{number: 701, headRepo: writerRenamed, headID: writerForkID, headRef: "popup-fix", commits: []string{"Do the work\n\nDispatch: " + r.issue}})
			r.seed(p, writerSeed{headRepo: writerRenamed, headRepoID: writerForkID, issue: r.issue})
			r.overtake(p, func(tx pgx.Tx) {
				if changes {
					setLocked(r, p, writerRenamed, writerForkID, newCredit)(tx)
				}
			}, (*writerRig).refresh)
			if !changes {
				r.check("unchanged row still holds the issue named by the whole history", p, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, commits: 1})
				return
			}
			r.check("the locked row no longer holds the named issue after the rename", p, writerWant{issue: newCredit, headRepo: writerRenamed, headRepoID: writerForkID, incomplete: true, commits: 1})
		})
	}
}

func TestIndependentForkTransferAndReusedNameWithNewerEvents(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := writerPull{repo: parentRepo, number: 702, headRef: "legion/" + r.issue}
	intake := newIntake(tuningFor(t), nil, r.pool, nil, r.client, events.NewBroker(), nil, NewAttributor())
	at, err := time.Parse(time.RFC3339, writerReadAt)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		stage, name string
		id          int64
		withID      bool
		want        writerWant
	}{
		{"initial fork", forkRepo, writerForkID, true, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID}},
		{"renamed fork", writerRenamed, writerForkID, true, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID}},
		{"unproven transfer", writerStranger, writerForkID, false, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, incomplete: true}},
		{"same ID after transfer", writerStranger, writerForkID, true, writerWant{issue: r.issue, headRepo: writerStranger, headRepoID: writerForkID}},
		{"original name reused", forkRepo, writerOtherID, true, writerWant{headRepo: writerStranger, headRepoID: writerForkID}},
		{"reused name read again", forkRepo, writerOtherID, true, writerWant{headRepo: writerStranger, headRepoID: writerForkID}},
	} {
		p.headRepo, p.headID = row.name, row.id
		r.serve(p)
		envelope := p.envelope(row.withID)
		at = at.Add(time.Second)
		envelope["updated_at"] = at.Format(time.RFC3339)
		if _, err := intake.recordPullRequestHead(r.ctx, envelope, p.number); err != nil {
			t.Fatalf("%s: %v", row.stage, err)
		}
		r.check(row.stage, p, row.want)
	}
}

func TestIndependentRetestDeletedHeadUsesLockedNameWhenVerdictStillAgrees(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 803, deleted: true, headRef: "legion/" + r.issue})
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue})
	r.overtake(p, setLocked(r, p, writerRenamed, writerForkID, r.issue), (*writerRig).refresh)
	r.check("the newly locked name is used without dropping credit when the issue still agrees", p,
		writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, commits: 0})
}

func TestIndependentRetestStoredPassAlsoStopsWhenForkOverrideDisappears(t *testing.T) {
	t.Parallel()
	for _, changes := range []bool{false, true} {
		t.Run(fmt.Sprint(changes), func(t *testing.T) {
			r := newWriterRig(t, true)
			p := writerPull{repo: parentRepo, number: 804, headRef: "legion/" + r.issue}
			r.storedPassRow(p, new(parentRepo), writerSeed{headRepo: forkRepo}, nil)
			r.overtake(p, func(tx pgx.Tx) {
				if changes {
					setLocked(r, p, parentRepo, 0, "")(tx)
				}
			}, func(r *writerRig, _ writerPull) error {
				_, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch)
				return err
			})
			if changes {
				r.storedCredits("the locked head no longer triggers the fork override", p, "", "")
				r.storedPass()
				r.storedCredits("the next pass sees the base head directly", p, "", "")
			} else {
				r.storedCredits("an unchanged S11 fork holds the issue by its branch", p, r.issue, r.issue)
			}
		})
	}
}
