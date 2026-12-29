package delivery

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func issueWindowEvents(t *testing.T, pool *store.Pool) map[string]int {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select coalesce(issue_key, ''), coalesce(artifact_id::text, ''), coalesce(project_key, ''), type, actor, payload, notify from events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := map[string]int{}
	for rows.Next() {
		var issue, artifact, project, kind string
		var actor, payload []byte
		var notify bool
		if err := rows.Scan(&issue, &artifact, &project, &kind, &actor, &payload, &notify); err != nil {
			t.Fatal(err)
		}
		found[issueWindowEventKey(t, issue, artifact, project, kind, actor, payload, notify)]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}

func issueWindowEventKey(t *testing.T, issue, artifact, project, kind string, actor, payload []byte, notify bool) string {
	t.Helper()
	canonical := func(raw []byte) string {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%t", issue, artifact, project, kind, canonical(actor), canonical(payload), notify)
}

func requireIssueWindowEvents(t *testing.T, pool *store.Pool, before map[string]int, added ...model.Event) {
	t.Helper()
	want := maps.Clone(before)
	for _, event := range added {
		actor, err := json.Marshal(event.Actor)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatal(err)
		}
		want[issueWindowEventKey(t, creditedTo(event.IssueKey), creditedTo(event.ArtifactID), creditedTo(event.ProjectKey), event.Type, actor, payload, events.NewBroker().Notify(event))]++
	}
	if got := issueWindowEvents(t, pool); !maps.Equal(got, want) {
		t.Fatalf("event multiset = %v, want %v", got, want)
	}
}

func requireIssueWindowWithoutXID(t *testing.T, pool *store.Pool, holder pgx.Tx, pid uint32, done <-chan error) {
	t.Helper()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
		t.Fatalf("backend %d answered before waiting for the sole owner holder: %v", pid, err)
	}
	var holders int
	if err := holder.QueryRow(t.Context(), `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted`).Scan(&holders); err != nil || holders != 1 {
		t.Fatalf("the holder has %d granted advisory locks, %v; want exactly the target owner", holders, err)
	}
	var xid *string
	var sameDatabase bool
	if err := pool.QueryRow(t.Context(), `select datname = current_database(), backend_xid::text from pg_stat_activity where pid = $1`, pid).Scan(&sameDatabase, &xid); err != nil || !sameDatabase {
		t.Fatalf("identify backend %d: same database %v, %v", pid, sameDatabase, err)
	}
	if holds := holdsTransactionID(t, pool, pid); holds || xid != nil {
		t.Fatalf("backend %d waits on the owner with a permanent transactionid lock %v and backend_xid %v; want neither", pid, holds, xid)
	}
}

func runIssueOwnerWindow(t *testing.T, pool *store.Pool, issue string, call func(*store.Pool) error) {
	t.Helper()
	holder := holdIssueOwnerLock(t, t.Context(), pool, issue)
	writer, pid := oneConnectionPool(t, pool)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- call(writer)
	}()
	defer func() {
		_ = holder.Rollback(t.Context())
		testwait.Receive(t, "the owner-first writer to stop before its pool closes", finished)
	}()
	requireIssueWindowWithoutXID(t, pool, holder, pid, done)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the owner-first writer", done); err != nil {
		t.Fatal(err)
	}
}

func TestPullRequestHeadWaitsForEveryIssueOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, wrapper := range []string{"upsert", "stored commit pulls", "refresh", "envelope"} {
		for _, held := range []string{"previous", "new"} {
			t.Run(wrapper+"/"+held, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				left, reached := seedHeadIssue(t, ctx, pool, 70), seedHeadIssue(t, ctx, pool, 71)
				const number = 2701
				head := attributedHeadRow(number, &left, sourceTitleBody)
				if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
					t.Fatal(err)
				}
				head.IssueKey, head.HeadRef, head.AttributionSource = &reached, "legion/"+reached, string(sourceBranch)
				head.AttributionReason = "the head branch " + head.HeadRef
				broker, fake := events.NewBroker(), newFakeGitHub(t)
				fake.handle("GET /repos/acme/widgets/pulls/2701", func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, map[string]any{"number": number, "title": head.Title, "body": "", "html_url": head.URL, "state": "open", "head": map[string]any{"sha": head.HeadSHA, "ref": head.HeadRef, "repo": map[string]any{"full_name": head.Repo}}, "base": map[string]any{"ref": head.BaseRef, "repo": map[string]any{"full_name": head.Repo}}})
				})
				owner := left
				if held == "new" {
					owner = reached
				}
				before := issueWindowEvents(t, pool)
				runIssueOwnerWindow(t, pool, owner, func(writer *store.Pool) error {
					switch wrapper {
					case "stored commit pulls":
						_, err := StoreCommitPulls(ctx, writer, broker, CommitPulls{Heads: []PullRequestHead{head}})
						return err
					case "refresh":
						return NewAttributor().RefreshPullRequestHead(ctx, writer, fake.newTestClient(), broker, nil, head.Repo, number, time.Now())
					case "envelope":
						in := newIntake(tuningFor(t), nil, writer, nil, fake.newTestClient(), broker, nil, NewAttributor())
						_, err := in.recordPullRequestHead(withDeliveryID(ctx, "owner-window-envelope"), map[string]string{"repo": head.Repo, "head_repo": head.Repo, "url": head.URL, "title": head.Title, "state": head.State, "head_sha": head.HeadSHA, "head_ref": head.HeadRef, "base_ref": head.BaseRef}, number)
						return err
					default:
						return UpsertPullRequestHead(withDeliveryID(ctx, "owner-window-head"), writer, broker, head)
					}
				})
				if got := readHead(t, ctx, pool, head.Repo, number); creditedTo(got.IssueKey) != reached {
					t.Fatalf("head issue = %q, want %q", creditedTo(got.IssueKey), reached)
				}
				requireIssueWindowEvents(t, pool, before, attributionMoveEvents(head.Repo, number, head.URL, &left, &reached, head.AttributionSource, head.AttributionReason)...)
			})
		}
	}
}

func TestDroppedHeadWaitsForEveryIssueOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, wrapper := range []string{"spelling", "parent row", "parent pass"} {
		for _, held := range []string{"previous", "new"} {
			t.Run(wrapper+"/"+held, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				left, reached := seedHeadIssue(t, ctx, pool, 70), seedHeadIssue(t, ctx, pool, 71)
				const number = 2702
				dropped, survivor := forkRepo, parentRepo
				if wrapper == "spelling" {
					dropped, survivor = "acme/widgets", "Acme/Widgets"
				}
				for _, repo := range []string{dropped, survivor} {
					if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, attribution_source) values ($1, $2, $3, 'legion/work', 'main', 'open', 'none')`, repo, number, firstSourceHead(number)); err != nil {
						t.Fatal(err)
					}
				}
				if wrapper == "spelling" {
					if err := pool.QueryRow(ctx, `select repo from pull_request_heads where lower(repo) = 'acme/widgets' and number = $1 order by repo limit 1`, number).Scan(&survivor); err != nil {
						t.Fatal(err)
					}
					if survivor == dropped {
						dropped = "Acme/Widgets"
					}
				}
				url := fmt.Sprintf("https://github.com/%s/pull/%d", survivor, number)
				for _, row := range []struct{ repo, issue string }{{dropped, left}, {survivor, reached}} {
					if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $3, attribution_source = 'branch', url = $4 where repo = $1 and number = $2`, row.repo, number, row.issue, url); err != nil {
						t.Fatal(err)
					}
				}
				broker, owner := events.NewBroker(), left
				if held == "new" {
					owner = reached
				}
				before := issueWindowEvents(t, pool)
				runIssueOwnerWindow(t, pool, owner, func(writer *store.Pool) error {
					if wrapper == "spelling" {
						head := attributedHeadRow(number, &reached, sourceBranch)
						head.Repo, head.URL = dropped, url
						return UpsertPullRequestHead(ctx, writer, broker, head)
					}
					fake := newFakeGitHub(t)
					fake.answerInstallation(parentRepo, http.StatusNotFound)
					serveForkOf(t, fake, forkRepo, parentRepo)
					fake.handle("GET /repos/upstream/widgets/pulls/2702", func(w http.ResponseWriter, _ *http.Request) {
						mustEncode(t, w, parentPullJSON(number, "the work", "legion/work", firstSourceHead(number), "open"))
					})
					r := NewReconcile(writer, fake.newTestClient(), broker, NewAttributor())
					if wrapper == "parent pass" {
						_, err := r.moveParentPullRequests(ctx)
						return err
					}
					moved, err := r.moveParentRow(ctx, parentRowCandidate{repo: dropped, number: number, urlRepo: survivor})
					if err == nil && !moved {
						return fmt.Errorf("parent row did not move")
					}
					return err
				})
				if got := headRepos(t, ctx, pool, number); !slices.Equal(got, []string{survivor}) {
					t.Fatalf("head repositories = %v, want only %s", got, survivor)
				}
				reason := "the head row stored as " + dropped + " was dropped for the one stored as " + survivor
				requireIssueWindowEvents(t, pool, before, attributionMoveEvents(survivor, number, url, &left, &reached, string(sourceBranch), reason)...)
			})
		}
	}
}

func TestStoredAttributionWaitsForEveryIssueOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, held := range []string{"previous", "new"} {
		t.Run(held, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			const number = 2703
			m.merge(number, &firstSourcePull{title: "the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"the work"}})
			m.link(m.issues.own, firstSourceURL(number))
			owner := m.issues.bystander
			if held == "new" {
				owner = m.issues.own
			}
			before := issueWindowEvents(t, m.pool)
			runIssueOwnerWindow(t, m.pool, owner, func(writer *store.Pool) error {
				_, err := NewAttributor().AttributePullRequests(m.ctx, writer, m.broker, AttributionResolveBatch)
				return err
			})
			m.credited(number, "the stored pass", m.issues.own)
			reason := "the external link " + firstSourceURL(number) + " on " + m.issues.own
			want := attributionMoveEvents(gadgetsRepo, number, firstSourceURL(number), &m.issues.bystander, &m.issues.own, string(sourceExternalLink), reason)
			want = append(want, model.Event{IssueKey: &m.issues.own, Type: FinalizedEventType, Actor: FinalizedEventActor, Payload: PullRequestFinalizedEventPayload{Repository: gadgetsRepo, Number: number, Head: firstSourceHead(number), Merge: firstSourceMerge(number), State: "merged", Base: "main"}})
			requireIssueWindowEvents(t, m.pool, before, want...)
		})
	}
}

func TestStoredFinalizationWaitsForTheIssueItsNewOwnerBlocksWithoutXID(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	if _, err := m.pool.Exec(m.ctx, `insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())`, gadgetsRepo); err != nil {
		t.Fatal(err)
	}
	const number = 2706
	m.merge(number, &firstSourcePull{title: "the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"the work"}})
	if _, err := m.pool.Exec(m.ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, m.issues.other, m.issues.own); err != nil {
		t.Fatal(err)
	}
	m.link(m.issues.own, firstSourceURL(number))
	before := issueWindowEvents(t, m.pool)
	runIssueOwnerWindow(t, m.pool, m.issues.other, func(writer *store.Pool) error {
		_, err := NewAttributor().AttributePullRequests(m.ctx, writer, m.broker, AttributionResolveBatch)
		return err
	})
	m.credited(number, "the stored pass", m.issues.own)
	reason := "the external link " + firstSourceURL(number) + " on " + m.issues.own
	want := attributionMoveEvents(gadgetsRepo, number, firstSourceURL(number), &m.issues.bystander, &m.issues.own, string(sourceExternalLink), reason)
	want = append(want,
		model.Event{IssueKey: &m.issues.own, Type: FinalizedEventType, Actor: FinalizedEventActor, Payload: PullRequestFinalizedEventPayload{Repository: gadgetsRepo, Number: number, Head: firstSourceHead(number), Merge: firstSourceMerge(number), State: "merged", Base: "main", Protected: true}},
		model.Event{IssueKey: &m.issues.other, Type: model.IssueEligibilityChangedEventType, Actor: FinalizedEventActor, Payload: model.IssueEligibilityChangedEventPayload{Key: m.issues.other, IssueEligibility: model.NewIssueEligibility([]string{m.issues.own})}})
	requireIssueWindowEvents(t, m.pool, before, want...)
}
func TestAStoredAttributionBatchFreesTheNewIssueOfAJoinedMerge(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const source, target = 2740, 2741
	newTarget := seedGadgetsIssue(t, m.ctx, m.pool, 49)
	if _, err := m.pool.Exec(m.ctx, `insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())`, gadgetsRepo); err != nil {
		t.Fatal(err)
	}
	for _, number := range []int{source, target} {
		m.merge(number, &firstSourcePull{title: "the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"the work"}})
	}
	if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set merge_commit_sha = $3 where repo = $1 and number = $2`, gadgetsRepo, source, firstSourceHead(target)); err != nil {
		t.Fatal(err)
	}
	m.link(m.issues.own, firstSourceURL(source))
	m.link(newTarget, firstSourceURL(target))
	if _, err := m.pool.Exec(m.ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, m.issues.other, m.issues.own); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAttributor().AttributePullRequests(m.ctx, m.pool, m.broker, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute both joined merges in one batch: %v", err)
	}
	m.credited(source, "the joined batch", m.issues.own)
	m.credited(target, "the joined batch", newTarget)
	var notices int
	if err := m.pool.QueryRow(m.ctx, `select count(*) from events where issue_key = $1 and type = $2`, m.issues.other, model.IssueEligibilityChangedEventType).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("the issue freed by the moved source has %d eligibility events, %v; want one", notices, err)
	}
}

func TestHeadFinalizationWaitsForEveryIssueOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, held := range []string{"final event", "eligible issue"} {
		t.Run(held, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDefaultBranch(t, ctx, pool)
			issue, dependent := seedHeadIssue(t, ctx, pool, 2801), seedHeadIssue(t, ctx, pool, 2802)
			if _, err := pool.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, dependent, issue); err != nil {
				t.Fatal(err)
			}
			head := attributedHeadRow(2801, &issue, sourceBranch)
			if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
				t.Fatal(err)
			}
			head.State, head.MergeCommitSHA = "merged", finalizedMerge
			owner := issue
			if held == "eligible issue" {
				owner = dependent
			}
			before := issueWindowEvents(t, pool)
			runIssueOwnerWindow(t, pool, owner, func(writer *store.Pool) error {
				return UpsertPullRequestHead(withDeliveryID(ctx, "final-owner-window"), writer, events.NewBroker(), head)
			})
			requireIssueWindowEvents(t, pool, before,
				model.Event{IssueKey: &issue, Type: FinalizedEventType, Actor: FinalizedEventActor, Payload: PullRequestFinalizedEventPayload{Repository: head.Repo, Number: head.Number, Head: head.HeadSHA, Merge: finalizedMerge, State: "merged", Base: "main", Protected: true}},
				model.Event{IssueKey: &dependent, Type: model.IssueEligibilityChangedEventType, Actor: FinalizedEventActor, Payload: model.IssueEligibilityChangedEventPayload{Key: dependent, IssueEligibility: model.NewIssueEligibility([]string{issue})}})
		})
	}
}

func TestRepositoryBranchWaitsForEveryFinalizationOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, wrapper := range []string{"repository read", "window reconcile"} {
		for _, held := range []string{"final event", "eligible issue"} {
			t.Run(wrapper+"/"+held, func(t *testing.T) {
				t.Parallel()
				r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
				pool, ctx, broker := r.pool, t.Context(), events.NewBroker()
				issue, dependent := seedHeadIssue(t, ctx, pool, 2811), seedHeadIssue(t, ctx, pool, 2812)
				if _, err := pool.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, dependent, issue); err != nil {
					t.Fatal(err)
				}
				if err := recordRepositoryBranch(ctx, pool, broker, "acme/widgets", "trunk", time.Now().Add(-time.Hour)); err != nil {
					t.Fatal(err)
				}
				head := attributedHeadRow(2811, &issue, sourceBranch)
				head.State, head.MergeCommitSHA = "merged", finalizedMerge
				if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
					t.Fatal(err)
				}
				owner := issue
				if held == "eligible issue" {
					owner = dependent
				}
				before := issueWindowEvents(t, pool)
				runIssueOwnerWindow(t, pool, owner, func(writer *store.Pool) error {
					if wrapper == "repository read" {
						return recordRepositoryBranch(ctx, writer, broker, "acme/widgets", "main", time.Now())
					}
					r.pool = writer
					r.WithHeads(r.attributor, broker)
					return r.Pass(ctx)
				})
				requireIssueWindowEvents(t, pool, before,
					model.Event{IssueKey: &issue, Type: FinalizedEventType, Actor: FinalizedEventActor, Payload: PullRequestFinalizedEventPayload{Repository: head.Repo, Number: head.Number, Head: head.HeadSHA, Merge: finalizedMerge, State: "merged", Base: "main", Protected: true}},
					model.Event{IssueKey: &dependent, Type: model.IssueEligibilityChangedEventType, Actor: FinalizedEventActor, Payload: model.IssueEligibilityChangedEventPayload{Key: dependent, IssueEligibility: model.NewIssueEligibility([]string{issue})}})
			})
		}
	}
}
