package delivery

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

func TestIndependentInstalledParentUnknownHeadWaitsUntilGitHubConfirmsDeletion(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 693, deleted: true, headRef: "popup-fix", title: "Fix " + r.issue, commits: []string{"Dispatch: " + r.issue}})
	r.seed(p, writerSeed{issue: r.issue})
	if err := r.event(p, false); err != nil {
		t.Fatal(err)
	}
	// A27 keeps the stored issue because an omitted head provides no new identity evidence.
	r.check("an installed parent's event with no head or stored identity", p, writerWant{issue: r.issue, incomplete: true, commits: 0})
	due, err := ListStalePullRequestHeads(r.ctx, r.pool, 1)
	if err != nil || len(due) != 1 || due[0].Repo != p.repo || due[0].Number != p.number {
		t.Fatalf("control: the unresolved event offers %+v, %v; want %s ready for a refresh", due, err, p.key())
	}
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("GitHub confirms that the head is gone", p, writerWant{commits: 0})
	if due, err := ListStalePullRequestHeads(r.ctx, r.pool, 1); err != nil || len(due) != 0 {
		t.Errorf("after GitHub confirms deletion, the reconcile still offers %+v, %v; want no repeat read", due, err)
	}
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
			x, err := a.ReadCommitPulls(r.ctx, r.pool, r.client, nil, first, p.sha(), now)
			if err != nil || len(x.Heads) != 1 {
				t.Fatalf("read through %s: %+v, %v", first, x, err)
			}
			y, err := a.ReadCommitPulls(r.ctx, r.pool, r.client, nil, second, p.sha(), now.Add(time.Second))
			if err != nil || len(y.Heads) != 1 {
				t.Fatalf("read through %s: %+v, %v", second, y, err)
			}
			for i, pulls := range []CommitPulls{x, y} {
				if n, err := StoreCommitPulls(r.ctx, r.pool, b, pulls, StoredCommitPulls{}); err != nil || n != 1 {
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
			r.storedPassRow(p, new(parentRepo), writerSeed{pullRepoID: testRepositoryID(parentRepo)}, nil)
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

func TestAPreviouslyCreditedForkWithoutARepositoryIDWaitsForRefresh(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 699, headRepo: forkRepo, headRef: "legion/" + r.issue})
	r.seed(p, writerSeed{headRepo: forkRepo, issue: r.issue})
	if old := r.row(p.repo, p.number); !old.found || old.issue != r.issue || old.headRepoID != 0 {
		t.Fatalf("control: expected stored credit %q with no repository ID, got %+v", r.issue, old)
	}
	if err := r.event(p, false); err != nil {
		t.Fatal(err)
	}
	if row := r.row(p.repo, p.number); !row.found || row.issue != "" {
		t.Fatalf("fork head with no repository ID after an updated envelope: %+v, want its row with no issue credit", row)
	}
	p.headID = writerForkID
	r.serve(p)
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	if row := r.row(p.repo, p.number); row.issue != r.issue || row.headRepoID != writerForkID {
		t.Fatalf("fork head after the refresh supplies the recorded repository ID: %+v, want credit %q", row, r.issue)
	}
}

// A write's read through the fork's commit records the fork's GitHub id from GitHub's answer for a
// project that has none (recordAnsweredRepositoryID, #17548), so the parent's pull request keyed
// under the parent is credited at this first read. A project that recorded another repository's
// id under the name keeps it, so the fork's pull request holds no credit there. INFRA-10289 tracks
// recovery for projects that reach attribution with no recorded id.
func TestAParentPullRequestReadThroughItsForkCreditsOnlyTheForksRecordedID(t *testing.T) {
	t.Parallel()
	const reusedID = 41
	for _, tc := range []struct {
		name      string
		projectID int64
		recorded  int64
		credited  bool
	}{
		{"project ID missing: the read records the fork's ID", 0, writerForkID, true},
		{"control: project recorded the fork ID", writerForkID, writerForkID, true},
		{"project recorded the ID of a repository that reused the name", reusedID, reusedID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWriterRig(t, true)
			recordedID := func() int64 {
				t.Helper()
				var id int64
				if err := r.pool.QueryRow(r.ctx, `select coalesce((select repository_id from project_repository_ids
					where project = $1 and repo = lower($2)), 0)`, deliveryProject, forkRepo).Scan(&id); err != nil {
					t.Fatal(err)
				}
				return id
			}
			// Each case clears the pool's id first, so a seed that wrote nothing fails here in every case.
			for _, id := range []int64{0, tc.projectID} {
				seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, forkRepo, id)
				if seeded := recordedID(); seeded != id {
					t.Fatalf("before the read %s holds ID %d for %s, want the seeded %d", deliveryProject, seeded, forkRepo, id)
				}
			}
			p := r.serve(writerPull{number: 804, headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue})
			r.commitPulls[forkRepo+"@"+p.sha()] = []writerPull{p}
			n, atHead, err := NewAttributor().ReadThroughCommitPulls(r.ctx, r.pool, r.client, events.NewBroker(), forkRepo, p.sha(), time.Now())
			if err != nil || n != 1 || !atHead {
				t.Fatalf("read the installed parent's pull request through its fork: wrote %d, at head %v, error %v", n, atHead, err)
			}
			recorded := recordedID()
			want := ""
			if tc.credited {
				want = r.issue
			}
			row := r.row(parentRepo, p.number)
			if recorded != tc.recorded || !row.found || row.headRepo != forkRepo || row.headRepoID != writerForkID || row.issue != want {
				t.Fatalf("parent pull request with fork ID %d: %s holds ID %d for %s (want %d), row %+v, want a row under %s with issue credit %q",
					writerForkID, deliveryProject, recorded, forkRepo, tc.recorded, row, parentRepo, want)
			}
		})
	}
}

func TestIndependentCompletedMergeWithUnknownForkDefersNewAttribution(t *testing.T) {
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
	if err := r.pool.QueryRow(r.ctx, `select attribution_inputs_stale from delivery_pull_requests where repo = $1 and number = $2`, p.repo, p.number).Scan(&stale); err != nil || !stale {
		t.Errorf("stored inputs marked stale %v, %v; want a refresh before the unverified merge inputs can decide attribution", stale, err)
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
			// The keys a read of the fork's commit list stored decide: the refresh pages no list of a
			// row keyed under the parent, as main's paged none.
			storeTestCommitKeys(t, r.ctx, r.pool, p.repo, p.number, p.sha(), "main", p.commits...)
			attributor := NewAttributor().WithMergeWindow([]string{p.repo})
			r.overtake(p, func(tx pgx.Tx) {
				if changes {
					setLocked(r, p, writerRenamed, writerForkID, newCredit)(tx)
				}
			}, func(r *writerRig, p writerPull) error {
				return attributor.RefreshPullRequestHead(r.ctx, r.pool, r.client, events.NewBroker(), nil, p.repo, p.number, time.Now())
			})
			if !changes {
				r.check("unchanged row still holds the issue named by the whole history", p, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, commits: 0})
				return
			}
			r.check("the locked row no longer holds the named issue after the rename", p, writerWant{issue: newCredit, headRepo: writerRenamed, headRepoID: writerForkID, incomplete: true, commits: 0})
			var deferred bool
			if err := r.pool.QueryRow(r.ctx, `
				select due_at > clock_timestamp() from pull_request_link_reads where repo = lower($1) and number = $2`,
				p.repo, p.number).Scan(&deferred); err != nil || !deferred {
				t.Errorf("the overtaken refresh must owe the merge window a delayed read: deferred %v, error %v", deferred, err)
			}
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
		{"unproven transfer", writerStranger, writerForkID, false, writerWant{headRepo: writerRenamed, headRepoID: writerForkID, unread: true}},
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
			r.storedPassRow(p, new(parentRepo), writerSeed{headRepo: forkRepo, headRepoID: writerForkID}, nil)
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
