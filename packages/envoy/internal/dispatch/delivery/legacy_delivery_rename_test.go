package delivery

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const renamedGadgetsRepo = "acme-corp/gadgets"

type renamedDelivery struct {
	*everyMove
	number  int
	pull    *firstSourcePull
	facts   map[string]any
	headed  bool
	pulls   atomic.Int32
	commits atomic.Int32
}

type renamedReads struct {
	pulls, commits int32
}

type renamedRow struct {
	partial        bool
	stale          bool
	waiting        bool
	unfetchable    bool
	inputsRead     bool
	issue          string
	headRepo       string
	mergeCommit    string
	commitKeys     []string
	commitTrailers []string
	sessions       []string
}

func serveRenamedPull(t *testing.T, number int) *renamedDelivery {
	t.Helper()
	r := &renamedDelivery{everyMove: newEveryMove(t), number: number, facts: map[string]any{"created_at": firstSourceUpdated}}
	r.pull = &firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "topic", merged: true,
		commits: []string{"Do the work\n\nDispatch: " + r.issues.own + "\nOmp-Session: ses-renamed"},
	}
	path := "/repos/" + gadgetsRepo + "/pulls/" + strconv.Itoa(number)
	r.fake.handle("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
		r.pulls.Add(1)
		answer := firstSourcePullJSON(number, *r.pull)
		answer["html_url"] = "https://github.com/" + r.pull.baseRepository() + "/pull/" + strconv.Itoa(number)
		if repository, named := answer["head"].(map[string]any)["repo"].(map[string]any); named {
			repository["id"] = testRepositoryID(gadgetsRepo)
		}
		maps.Copy(answer, r.facts)
		mustEncode(t, w, answer)
	})
	r.fake.handle("GET "+path+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		r.commits.Add(1)
		mustEncode(t, w, firstSourceCommitsJSON(number, *r.pull))
	})
	return r
}

func newRenamedDelivery(t *testing.T, number int, partial, renamed bool) *renamedDelivery {
	t.Helper()
	r := serveRenamedPull(t, number)
	r.storeHead()
	r.storeDelivery(partial, "")
	if renamed {
		r.rename()
	}
	return r
}

func (r *renamedDelivery) storeHead() {
	r.t.Helper()
	r.refresh(r.number)
	if n := count(r.t, r.ctx, r.pool, `select count(*) from pull_request_heads
		where repo = $1 and number = $2 and state = 'merged' and issue_key = $3
			and pull_repository_id = $4 and pull_request_id = $5`,
		gadgetsRepo, r.number, r.issues.own, testRepositoryID(gadgetsRepo), testPullRequestID(gadgetsRepo, r.number)); n != 1 {
		r.t.Fatalf("%d merged heads of #%d hold %s and GitHub's ids before the rename, want 1", n, r.number, r.issues.own)
	}
	r.headed = true
}

func (r *renamedDelivery) setHead(set string, args ...any) {
	r.t.Helper()
	tag, err := r.pool.Exec(r.ctx, `update pull_request_heads set `+set+` where repo = $1 and number = $2`,
		append([]any{gadgetsRepo, r.number}, args...)...)
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("set %s on the head of #%d: %d rows, %v", set, r.number, tag.RowsAffected(), err)
	}
}

func (r *renamedDelivery) storeDelivery(partial bool, mergeCommit string) {
	r.t.Helper()
	row := DeliveryPullRequest{
		Repo: gadgetsRepo, Number: r.number, Title: r.pull.title, URL: firstSourceURL(r.number), Author: "octocat",
		CreatedAt: &firstSourceMerged, MergedAt: &firstSourceMerged, Partial: partial,
	}
	if mergeCommit != "" {
		row.MergeCommitSHA = &mergeCommit
	}
	if err := UpsertPullRequest(r.ctx, r.pool, row); err != nil {
		r.t.Fatalf("store #%d before the rename, partial %t: %v", r.number, partial, err)
	}
}

func (r *renamedDelivery) rename() {
	r.pull.baseRepo, r.pull.headRepo = renamedGadgetsRepo, renamedGadgetsRepo
}

func (r *renamedDelivery) complete() {
	r.t.Helper()
	if err := NewReconcile(r.pool, r.fake.newTestClient(), r.broker, NewAttributor()).reconcilePartialPullRequests(r.ctx); err != nil {
		r.t.Fatalf("complete the partial rows: %v", err)
	}
}

func (r *renamedDelivery) readsOf(steps ...func()) renamedReads {
	r.t.Helper()
	pulls, commits := r.pulls.Load(), r.commits.Load()
	for _, step := range steps {
		step()
	}
	return renamedReads{pulls: r.pulls.Load() - pulls, commits: r.commits.Load() - commits}
}

func (r *renamedDelivery) row() renamedRow {
	r.t.Helper()
	var row renamedRow
	if err := r.pool.QueryRow(r.ctx, `
		select partial, attribution_inputs_stale, attribution_retry_after is not null, unfetchable_at is not null,
			attribution_title_keys is not null and attribution_title_only_keys is not null and attribution_body_trailer_keys is not null,
			coalesce(issue_key, ''), coalesce(attribution_head_repo, ''), coalesce(merge_commit_sha, ''),
			attribution_commit_keys, attribution_commit_trailer_keys, sessions
		from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, r.number).Scan(
		&row.partial, &row.stale, &row.waiting, &row.unfetchable, &row.inputsRead,
		&row.issue, &row.headRepo, &row.mergeCommit, &row.commitKeys, &row.commitTrailers, &row.sessions); err != nil {
		r.t.Fatalf("read the delivery row of #%d: %v", r.number, err)
	}
	return row
}

func (r *renamedDelivery) wantSettled(mergeCommit string) {
	r.t.Helper()
	check := func(step string) {
		r.t.Helper()
		want := renamedRow{
			inputsRead: true, issue: r.issues.own, headRepo: gadgetsRepo, mergeCommit: mergeCommit,
			commitKeys: []string{r.issues.own}, commitTrailers: []string{r.issues.own}, sessions: []string{"ses-renamed"},
		}
		if got := r.row(); !reflect.DeepEqual(got, want) {
			r.t.Errorf("after %s #%d's delivery row is %+v, want %+v", step, r.number, got, want)
		}
		if got, want := r.moves(), (map[string]int{r.issues.own: 1}); !sameCounts(got, want) {
			r.t.Errorf("after %s the issues carry %v attribution events, want %v", step, got, want)
		}
	}
	check("the first pass")
	if _, err := r.pool.Exec(r.ctx, `update delivery_pull_requests set attribution_retry_after = now() - interval '1 second'
		where repo = $1 and number = $2 and attribution_retry_after is not null`, gadgetsRepo, r.number); err != nil {
		r.t.Fatalf("make any retry of #%d due: %v", r.number, err)
	}
	if got := r.readsOf(r.complete, r.backfill, r.stored); got != (renamedReads{}) {
		r.t.Errorf("the next pass, with any retry due, made %+v reads of #%d, want none", got, r.number)
	}
	check("the next pass")
	if r.headed {
		r.credited(r.number, "two passes", r.issues.own)
	} else if delivery := storedIssueKey(r.t, r.ctx, r.pool, gadgetsRepo, r.number); delivery != r.issues.own {
		r.t.Errorf("after two passes #%d's delivery row is credited to %q, want %q", r.number, delivery, r.issues.own)
	}
}

func TestAPartialDeliveryIsCompletedAfterItsRepositoryWasRenamed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		number  int
		renamed bool
	}{
		{"control: the repository keeps its name", 2371, false},
		{"the repository renamed between the storage and the pass", 2372, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRenamedDelivery(t, tc.number, true, tc.renamed)
			if got, want := r.readsOf(r.complete), (renamedReads{pulls: 1, commits: 2}); got != want {
				t.Errorf("the completion made %+v reads of #%d, want %+v", got, tc.number, want)
			}
			r.backfill()
			r.stored()
			r.wantSettled(firstSourceMerge(tc.number))
		})
	}
}

func TestAnUnreadDeliveryReadsItsInputsAfterItsRepositoryWasRenamed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		number  int
		renamed bool
	}{
		{"control: the repository keeps its name", 2381, false},
		{"the repository renamed between the storage and the pass", 2382, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRenamedDelivery(t, tc.number, false, tc.renamed)
			if got, want := r.readsOf(r.backfill), (renamedReads{pulls: 1, commits: 1}); got != want {
				t.Errorf("the backfill made %+v reads of #%d, want %+v", got, tc.number, want)
			}
			r.stored()
			r.wantSettled("")
		})
	}
}

func TestAPartialDeliveryWithNoHeadIsCompletedAfterItsRepositoryWasRenamed(t *testing.T) {
	t.Parallel()
	kept, renamed := serveRenamedPull(t, 2373), serveRenamedPull(t, 2374)
	kept.storeDelivery(true, "")
	renamed.storeDelivery(true, "")
	renamed.rename()
	for _, r := range []*renamedDelivery{kept, renamed} {
		if got, want := r.readsOf(r.complete), (renamedReads{pulls: 1, commits: 2}); got != want {
			t.Errorf("the completion made %+v reads of #%d, want %+v", got, r.number, want)
		}
		r.backfill()
		r.stored()
		if got := r.readsOf(r.complete, r.backfill, r.stored); got != (renamedReads{}) {
			t.Errorf("the next pass made %+v reads of #%d, want none", got, r.number)
		}
	}
	keptRow, renamedRow := kept.row(), renamed.row()
	if keptRow.partial || keptRow.stale || keptRow.waiting || keptRow.unfetchable || !keptRow.inputsRead ||
		keptRow.mergeCommit != firstSourceMerge(kept.number) || !reflect.DeepEqual(keptRow.commitKeys, []string{kept.issues.own}) {
		t.Fatalf("control: the partial delivery was not completed: %+v", keptRow)
	}
	keptRow.mergeCommit = firstSourceMerge(renamed.number)
	if !reflect.DeepEqual(renamedRow, keptRow) {
		t.Errorf("the renamed delivery is %+v, want the row the repository kept under its name: %+v", renamedRow, keptRow)
	}
	if got, want := renamed.moves(), kept.moves(); !sameCounts(got, want) {
		t.Errorf("the renamed delivery carries %v attribution events, want the control's %v", got, want)
	}
}

func TestAnUnreadDeliveryWhoseHeadHasNoIDsReadsItsInputsAfterItsRepositoryWasRenamed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		number      int
		renamed     bool
		mergeCommit string
	}{
		{"control: the repository keeps its name", 2383, false, ""},
		{"the stored merge commit equals the answer's", 2384, true, firstSourceMerge(2384)},
		{"the stored times equal the answer's", 2385, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := serveRenamedPull(t, tc.number)
			r.storeHead()
			r.setHead("pull_repository_id = null, pull_request_id = null, attribution_rule = 0")
			r.storeDelivery(false, tc.mergeCommit)
			if tc.renamed {
				r.rename()
			}
			if got, want := r.readsOf(r.backfill), (renamedReads{pulls: 1, commits: 1}); got != want {
				t.Errorf("before the head refresh the backfill made %+v reads of #%d, want %+v", got, tc.number, want)
			}
			r.heads()
			r.backfill()
			r.stored()
			r.wantSettled(tc.mergeCommit)
		})
	}
}

func (r *renamedDelivery) change(rows int64, statement string, args ...any) {
	r.t.Helper()
	tag, err := r.pool.Exec(r.ctx, statement, args...)
	if err != nil || tag.RowsAffected() != rows {
		r.t.Fatalf("%s: %d rows, %v; want %d", statement, tag.RowsAffected(), err, rows)
	}
}

func (r *renamedDelivery) holdAnsweredIDs() {
	r.t.Helper()
	r.setHead("pull_repository_id = $3, pull_request_id = $4", testRepositoryID(gadgetsRepo), testPullRequestID(gadgetsRepo, r.number))
}

func (r *renamedDelivery) forgetRepositoryID(projects int64) {
	r.t.Helper()
	r.change(projects, `delete from project_repository_ids where repo = $1`, gadgetsRepo)
}

func (r *renamedDelivery) copyHeadOfNextPull(spelling string) {
	r.t.Helper()
	r.change(1, `insert into pull_request_heads
		select (jsonb_populate_record(null::pull_request_heads, to_jsonb(h) || jsonb_build_object(
			'repo', $3::text, 'pull_request_id', h.pull_request_id + 1))).*
		from pull_request_heads h where h.repo = $1 and h.number = $2`, gadgetsRepo, r.number, spelling)
}

func (r *renamedDelivery) answerAnotherPull() {
	r.rename()
	repository := map[string]any{"id": testRepositoryID(renamedGadgetsRepo), "full_name": renamedGadgetsRepo}
	r.facts["id"] = testPullRequestID(renamedGadgetsRepo, r.number)
	r.facts["base"] = map[string]any{"ref": "main", "repo": repository}
	r.facts["head"] = map[string]any{"ref": r.pull.branch, "sha": firstSourceHead(r.number), "repo": repository}
}

func (r *renamedDelivery) refusedUntil(partial bool, mergeCommit string, identify func()) {
	r.t.Helper()
	pass, refused, accepted := r.backfill, renamedReads{pulls: 1}, renamedReads{pulls: 1, commits: 1}
	if partial {
		pass, refused, accepted = r.complete, renamedReads{pulls: 1, commits: 1}, renamedReads{pulls: 1, commits: 2}
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if got := r.readsOf(pass); got != refused {
			r.t.Errorf("refused attempt %d made %+v reads, want %+v", attempt, got, refused)
		}
		if row := r.row(); !row.waiting || row.inputsRead || row.unfetchable || row.partial != partial || row.issue != "" || row.mergeCommit != mergeCommit {
			r.t.Errorf("refused attempt %d left %+v, want it waiting with nothing written", attempt, row)
		}
		if got := r.readsOf(pass); got != (renamedReads{}) {
			r.t.Errorf("before the retry a pass made %+v reads, want none", got)
		}
		r.change(1, `update delivery_pull_requests set attribution_retry_after = now() - interval '1 second'
			where repo = $1 and number = $2 and attribution_retry_after > now()`, gadgetsRepo, r.number)
	}
	identify()
	if got := r.readsOf(pass); got != accepted {
		r.t.Errorf("once identified the retry made %+v reads, want %+v", got, accepted)
	}
	if row := r.row(); row.partial || row.waiting || !row.inputsRead || !reflect.DeepEqual(row.sessions, []string{"ses-renamed"}) {
		r.t.Errorf("once identified the retry left %+v, want it complete with its inputs read", row)
	}
}

func TestARenamedDeliveryWaitsUntilTheHeldIDsMatch(t *testing.T) {
	t.Parallel()
	const number = 2391
	for _, tc := range []struct{ name, head string }{
		{"another repository id", "pull_repository_id = pull_repository_id + 1"},
		{"another pull request id", "pull_request_id = pull_request_id + 1"},
		{"another repository id alone", "pull_repository_id = pull_repository_id + 1, pull_request_id = null"},
		{"another pull request id alone", "pull_repository_id = null, pull_request_id = pull_request_id + 1"},
	} {
		for _, partial := range []bool{true, false} {
			t.Run(tc.name+", partial "+strconv.FormatBool(partial), func(t *testing.T) {
				t.Parallel()
				r := serveRenamedPull(t, number)
				r.storeHead()
				r.setHead(tc.head)
				r.storeDelivery(partial, firstSourceMerge(number))
				r.rename()
				r.refusedUntil(partial, firstSourceMerge(number), r.holdAnsweredIDs)
				r.stored()
				r.wantSettled(firstSourceMerge(number))
			})
		}
	}
}

func TestARenamedDeliveryIsIdentifiedByItsOneHeldID(t *testing.T) {
	t.Parallel()
	const number = 2398
	for _, tc := range []struct{ name, head string }{
		{"a repository id alone", "pull_request_id = null, attribution_rule = 0"},
		{"a pull request id alone", "pull_repository_id = null, attribution_rule = 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := serveRenamedPull(t, number)
			r.storeHead()
			r.setHead(tc.head)
			r.storeDelivery(false, firstSourceMerge(number))
			r.rename()
			if got, want := r.readsOf(r.backfill), (renamedReads{pulls: 1, commits: 1}); got != want {
				t.Errorf("before the head refresh the backfill made %+v reads, want %+v", got, want)
			}
			r.heads()
			r.backfill()
			r.stored()
			r.wantSettled(firstSourceMerge(number))
		})
	}
}

func TestARenamedDeliveryWaitsWhileAnotherHeadSpellingNamesAnotherPullRequest(t *testing.T) {
	t.Parallel()
	const number, spelling = 2392, "Acme/Gadgets"
	for _, tc := range []struct{ name, head string }{
		{"the followed spelling holds the answer's ids", "title = title"},
		{"the followed spelling holds no ids", "pull_repository_id = null, pull_request_id = null"},
	} {
		for _, partial := range []bool{true, false} {
			t.Run(tc.name+", partial "+strconv.FormatBool(partial), func(t *testing.T) {
				t.Parallel()
				r := serveRenamedPull(t, number)
				r.storeHead()
				r.copyHeadOfNextPull(spelling)
				r.setHead(tc.head)
				r.storeDelivery(partial, firstSourceMerge(number))
				r.rename()
				r.refusedUntil(partial, firstSourceMerge(number), func() {
					r.change(1, `delete from pull_request_heads where repo = $1 and number = $2`, spelling, number)
					r.holdAnsweredIDs()
				})
				r.stored()
				r.wantSettled(firstSourceMerge(number))
			})
		}
	}
}

func TestARenamedDeliveryWithNoHeldIDsWaitsUntilItsRepositoryOrMergeMatches(t *testing.T) {
	t.Parallel()
	const number = 2393
	for _, tc := range []struct {
		name        string
		mergeCommit string
		store       func(*renamedDelivery)
		identify    func(*renamedDelivery)
	}{
		{"another repository's pull request with the same merge commit, until no id is recorded", firstSourceMerge(number),
			(*renamedDelivery).answerAnotherPull,
			func(r *renamedDelivery) { r.forgetRepositoryID(1) }},
		{"the same where another project recorded that repository, until no id is recorded", firstSourceMerge(number),
			func(r *renamedDelivery) {
				r.answerAnotherPull()
				r.change(1, `insert into project_repository_ids (project, repo, repository_id) values ($1, $2, $3)`,
					deliveryProject, gadgetsRepo, testRepositoryID(renamedGadgetsRepo))
			},
			func(r *renamedDelivery) { r.forgetRepositoryID(2) }},
		{"no id recorded, another merge commit", firstSourceMerge(number),
			func(r *renamedDelivery) {
				r.rename()
				r.forgetRepositoryID(1)
				r.facts["merge_commit_sha"] = firstSourceMerge(number + 1)
			},
			func(r *renamedDelivery) { delete(r.facts, "merge_commit_sha") }},
		{"no id recorded and no merge commit stored, another merge time", "",
			func(r *renamedDelivery) {
				r.rename()
				r.forgetRepositoryID(1)
				r.facts["merged_at"] = "2026-11-28T12:57:01Z"
			},
			func(r *renamedDelivery) { delete(r.facts, "merged_at") }},
	} {
		for _, partial := range []bool{true, false} {
			t.Run(tc.name+", partial "+strconv.FormatBool(partial), func(t *testing.T) {
				t.Parallel()
				r := serveRenamedPull(t, number)
				r.storeDelivery(partial, tc.mergeCommit)
				tc.store(r)
				r.refusedUntil(partial, tc.mergeCommit, func() { tc.identify(r) })
				if issue := r.row().issue; issue != "" {
					t.Errorf("with no repository id recorded #%d is credited to %s, want nobody", number, issue)
				}
			})
		}
	}
}

func TestADeliveryWaitsWhileItsNameAnswersAnotherMerge(t *testing.T) {
	t.Parallel()
	const number = 2399
	stored, answered := firstSourceMerge(number), firstSourceMerge(number+1)
	for _, head := range append([]deliveredHead{{name: "no head"}}, unmergedHeads...) {
		for _, tc := range []struct{ name, agrees, completed string }{
			{"until the merge times agree", "merged_at", answered},
			{"until the merge commits agree", "merge_commit_sha", stored},
		} {
			for _, partial := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %s, partial %t", head.name, tc.name, partial), func(t *testing.T) {
					t.Parallel()
					r := serveRenamedPull(t, number)
					if head.state != "" {
						r.storeUnmergedHead(head.state, head.incomplete)
						r.setHead("pull_repository_id = null, pull_request_id = null")
					}
					r.storeDelivery(partial, stored)
					r.facts["merge_commit_sha"], r.facts["merged_at"] = answered, "2026-11-28T12:57:01Z"
					r.refusedUntil(partial, stored, func() {
						if head.state != "" {
							r.wantHead("the refused answers", head.state, !head.incomplete)
						}
						delete(r.facts, tc.agrees)
					})
					r.stored()
					mergeCommit := stored
					if partial {
						mergeCommit = tc.completed
					}
					if head.state != "" {
						r.wantHead("the accepted answer", "merged", true)
					}
					r.wantSettled(mergeCommit)
				})
			}
		}
	}
}

func (r *renamedDelivery) storeUnmergedHead(state string, incomplete bool) {
	r.t.Helper()
	if incomplete {
		now := time.Now()
		if err := UpsertPullRequestHead(r.ctx, r.pool, nil, PullRequestHead{
			Repo: gadgetsRepo, Number: r.number, HeadSHA: firstSourceHead(r.number), HeadRef: r.pull.branch, BaseRef: "main",
			State: state, AttributionSource: string(sourceNone), CheckedAt: &now,
		}); err != nil {
			r.t.Fatalf("store the %s head of #%d: %v", state, r.number, err)
		}
	} else {
		r.pull.merged, r.facts["state"] = false, state
		r.refresh(r.number)
		r.pull.merged, r.pull.updated = true, "2026-11-28T13:00:00Z"
		delete(r.facts, "state")
	}
	r.headed = true
	r.wantHead("the setup", state, !incomplete)
}

func (r *renamedDelivery) wantHead(step, state string, complete bool) {
	r.t.Helper()
	stands := readHead(r.t, r.ctx, r.pool, gadgetsRepo, r.number).State
	if read := headReadOf(r.t, r.ctx, r.pool, gadgetsRepo, r.number); stands != state || read.complete != complete || !read.read {
		r.t.Errorf("after %s #%d's head is %s, complete %t, read %t; want %s, complete %t, read true", step, r.number, stands, read.complete, read.read, state, complete)
	}
}

type deliveredHead struct {
	name, state string
	incomplete  bool
	held        string
}

var unmergedHeads = []deliveredHead{
	{name: "an open head", state: "open"},
	{name: "a closed head", state: "closed"},
	{name: "a closed head whose read was incomplete", state: "closed", incomplete: true},
}

func TestADeliveryWhoseHeadMissedTheMergeIsSettled(t *testing.T) {
	t.Parallel()
	const number = 2400
	for _, tc := range unmergedHeads {
		for _, partial := range []bool{true, false} {
			for _, relabeled := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, partial %t, a later label names another issue %t", tc.name, partial, relabeled), func(t *testing.T) {
					t.Parallel()
					r := serveRenamedPull(t, number)
					r.storeUnmergedHead(tc.state, tc.incomplete)
					r.storeDelivery(partial, "")
					pass, mergeCommit := r.backfill, ""
					if partial {
						pass, mergeCommit = r.complete, firstSourceMerge(number)
					}
					pass()
					r.wantHead("the pass", "merged", true)
					r.wantSettled(mergeCommit)
					r.pull.updated = "2026-11-28T14:00:00Z"
					if relabeled {
						r.pull.title = r.issues.bystander + ": the work"
					}
					intake := newIntake(tuningFor(t), nil, r.pool, deliveryTestLeases(t, r.pool), r.fake.newTestClient(), r.broker, nil, NewAttributor())
					if _, err := intake.handlePullRequestEnvelope(r.ctx, nil, firstSourceEnvelope(t, number, "labeled", *r.pull)); err != nil {
						t.Fatalf("handle the label of #%d: %v", number, err)
					}
					if !relabeled {
						r.moved("the label", number, "", r.issues.own, sourceCommitMessage, map[string]int{r.issues.own: 1})
						return
					}
					r.moved("the label", number, r.issues.own, r.issues.bystander, sourceTitleBody, map[string]int{r.issues.own: 2, r.issues.bystander: 1})
					r.credited(number, "the label", r.issues.bystander)
				})
			}
		}
	}
}

func TestADeliveryWaitsWhileItsUnmergedHeadIsNewerThanTheAnswer(t *testing.T) {
	t.Parallel()
	const number, newer = 2402, "2026-11-28T14:00:00Z"
	for _, tc := range unmergedHeads {
		for _, partial := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, partial %t", tc.name, partial), func(t *testing.T) {
				t.Parallel()
				r := serveRenamedPull(t, number)
				r.storeUnmergedHead(tc.state, tc.incomplete)
				r.setHead("event_at = $3::timestamptz", newer)
				r.storeDelivery(partial, "")
				before := r.row()
				pass, mergeCommit := r.backfill, ""
				if partial {
					pass, mergeCommit = r.complete, firstSourceMerge(number)
				}
				pass()
				r.wantHead("the older answer", tc.state, !tc.incomplete)
				if row := r.row(); !reflect.DeepEqual(row, before) {
					t.Errorf("the older answer left #%d's delivery row %+v, want it as it was, with no retry set: %+v", number, row, before)
				}
				r.pull.updated = newer
				pass()
				r.wantHead("the current answer", "merged", true)
				r.wantSettled(mergeCommit)
			})
		}
	}
}

func (r *renamedDelivery) wantSettledWithNobody(step, mergeCommit string) {
	r.t.Helper()
	want := renamedRow{inputsRead: true, mergeCommit: mergeCommit, commitKeys: []string{r.issues.own}, commitTrailers: []string{r.issues.own}, sessions: []string{"ses-renamed"}}
	if got := r.row(); !reflect.DeepEqual(got, want) {
		r.t.Errorf("after %s #%d's delivery row is %+v, want %+v", step, r.number, got, want)
	}
	if proved := count(r.t, r.ctx, r.pool, `select count(*) from delivery_pull_requests
		where repo = $1 and number = $2 and attribution_keys_head = $3 and attribution_keys_version = $4`,
		gadgetsRepo, r.number, firstSourceHead(r.number), wholeHistoryKeysVersion); proved != 1 {
		r.t.Errorf("after %s #%d's delivery row has no proof of its whole history", step, r.number)
	}
	if r.headed {
		r.wantHead(step, "merged", true)
		if head := readHead(r.t, r.ctx, r.pool, gadgetsRepo, r.number); head.IssueKey != nil {
			r.t.Errorf("after %s #%d's head is credited to %s, want nobody", step, r.number, *head.IssueKey)
		}
	}
	if got := r.moves(); !sameCounts(got, map[string]int{}) {
		r.t.Errorf("after %s the issues carry %v attribution events, want none", step, got)
	}
}

func TestADeliveryWhoseHeadRepositoryWasDeletedIsSettled(t *testing.T) {
	t.Parallel()
	const number = 2403
	settled := func(r *renamedDelivery, step, mergeCommit string) {
		r.t.Helper()
		r.wantSettledWithNobody(step, mergeCommit)
		if got := r.readsOf(r.complete, r.backfill, r.stored); got != (renamedReads{}) {
			r.t.Errorf("the pass after %s made %+v reads of #%d, want none", step, got, r.number)
		}
		r.wantSettledWithNobody("the pass after "+step, mergeCommit)
	}
	for _, state := range []string{"no", "an open", "a closed", "a merged"} {
		for _, partial := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s head, partial %t", state, partial), func(t *testing.T) {
				t.Parallel()
				r := serveRenamedPull(t, number)
				r.pull.forkDeleted = true
				switch state {
				case "an open":
					r.storeUnmergedHead("open", false)
				case "a closed":
					r.storeUnmergedHead("closed", false)
				case "a merged":
					r.refresh(number)
					r.setHead("credit_origin = null")
					r.headed = true
					r.wantHead("the setup", "merged", true)
				}
				r.storeDelivery(partial, "")
				pass, mergeCommit := r.backfill, ""
				if partial {
					pass, mergeCommit = r.complete, firstSourceMerge(number)
				}
				pass()
				settled(r, "the first pass", mergeCommit)
			})
		}
	}
	t.Run("the merge event", func(t *testing.T) {
		t.Parallel()
		r := serveRenamedPull(t, number)
		noRuns(t, r.fake)
		r.pull.forkDeleted, r.headed = true, true
		settings := seedDeliverySettings(t, r.ctx, r.pool)
		intake := newIntake(tuningFor(t), nil, r.pool, deliveryTestLeases(t, r.pool), r.fake.newTestClient(), r.broker, nil, NewAttributor())
		if wrote, err := intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "merge"), &settings, firstSourceEnvelope(t, number, "closed", *r.pull)); err != nil || !wrote {
			t.Fatalf("handle the merge of #%d: stored a delivery row %t, %v; want true, nil", number, wrote, err)
		}
		settled(r, "the merge", firstSourceMerge(number))
	})
}

func TestADeliveryFollowsAHeadReadThroughAFork(t *testing.T) {
	t.Parallel()
	const number = 2405
	head := fmt.Sprintf("%040x", number)
	for _, tc := range []struct {
		name, state       string
		commits, credited int
	}{
		{name: "an open head", state: "open", commits: 1},
		{name: "a closed head", state: "closed", commits: 1},
		{name: "a merged head", state: "merged", commits: 1},
		{name: "a merged head credited past its commit list", state: "merged", commits: 300, credited: 20},
	} {
		for _, partial := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, partial %t", tc.name, partial), func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				issue := seedHeadIssue(t, ctx, pool, 7)
				listed := issue
				if tc.commits > 1 {
					listed = ""
				}
				pull := parentPullJSON(number, "the work", "topic", head, "closed")
				pull["user"], pull["created_at"], pull["commits"] = map[string]any{"login": "octocat"}, "2026-12-10T05:13:17Z", tc.commits
				pull["base"].(map[string]any)["sha"] = fmt.Sprintf("%040x", 0xba5e)
				merge := func() {
					pull["state"], pull["merged"], pull["merged_at"], pull["updated_at"] = "closed", true, "2026-12-11T09:00:00Z", "2026-12-11T09:00:00Z"
					pull["merge_commit_sha"] = fmt.Sprintf("%040x", number+1)
				}
				if tc.state == "merged" {
					merge()
				} else {
					pull["state"] = tc.state
				}
				var counted []*atomic.Int32
				client := func(installed bool) *githubapp.Client {
					fake := newFakeGitHub(t)
					if !installed {
						fake.answerInstallation(parentRepo, http.StatusNotFound)
					}
					serveForkOf(t, fake, forkRepo, parentRepo)
					counted = append(counted, serveParentHistory(t, fake, number, pull, tc.credited, issue))
					return fake.newTestClient()
				}
				throughFork, installed := client(false), client(true)
				reads := func() (total int32) {
					for _, count := range counted {
						total += count.Load()
					}
					return total
				}
				wantHead := func(step, state, credit string, read bool) {
					t.Helper()
					row, _ := readParentRow(t, ctx, pool, parentRepo, number)
					if row.readViaText() != forkRepo || row.state != state || creditedTo(row.issueKey) != credit || !row.complete || (row.checkedAt != nil) != read {
						t.Errorf("after %s the head is %s, credited to %q, complete %t, read through %q, read %t; want %s, %q, true, %q, %t",
							step, row.state, creditedTo(row.issueKey), row.complete, row.readViaText(), row.checkedAt != nil, state, credit, forkRepo, read)
					}
					if held := heldRepositoryIDOf(t, ctx, pool, parentRepo, number); held != testRepositoryID(forkRepo) {
						t.Errorf("after %s the head is held by the repository id %d, want the fork's %d", step, held, testRepositoryID(forkRepo))
					}
				}
				wantDelivery := func(step, credit string) {
					t.Helper()
					var stored bool
					if err := pool.QueryRow(ctx, `select not partial and attribution_title_keys is not null and not attribution_inputs_stale
						and coalesce(merge_commit_sha, '') = case when $3 then $4 else '' end
						from delivery_pull_requests where repo = $1 and number = $2`, parentRepo, number, partial, fmt.Sprintf("%040x", number+1)).Scan(&stored); err != nil {
						t.Fatalf("read the delivery row after %s: %v", step, err)
					}
					if credit == "" {
						credit = "none"
					}
					if got := storedIssueKey(t, ctx, pool, parentRepo, number); !stored || got != credit {
						t.Errorf("after %s the delivery row is stored whole %t and credited to %s, want true and %s", step, stored, got, credit)
					}
				}
				if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, throughFork, events.NewBroker(), forkRepo, head, time.Now()); err != nil {
					t.Fatalf("read #%d through the fork: %v", number, err)
				}
				wantHead("the read-through", tc.state, listed, true)
				merge()
				created, merged := time.Date(2026, 12, 10, 5, 13, 17, 0, time.UTC), time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
				if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
					Repo: parentRepo, Number: number, Title: "the work", URL: parentURL(number), Author: "octocat",
					CreatedAt: &created, MergedAt: &merged, Partial: partial,
				}); err != nil {
					t.Fatalf("store the parent's delivery of #%d: %v", number, err)
				}

				deliver := func() {
					t.Helper()
					reconcile := NewReconcile(pool, installed, events.NewBroker(), NewAttributor())
					if err := reconcile.reconcilePartialPullRequests(ctx); err != nil {
						t.Fatalf("complete the partial rows: %v", err)
					}
					if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
						t.Fatalf("read the unread attribution inputs: %v", err)
					}
				}
				pass := func() {
					t.Helper()
					if err := NewReconcile(pool, throughFork, events.NewBroker(), NewAttributor()).ReadParentPullRequests(ctx, time.Now()); err != nil {
						t.Fatalf("refresh the head through the fork: %v", err)
					}
					deliver()
					if _, err := NewAttributor().AttributePullRequests(ctx, pool, events.NewBroker(), AttributionResolveBatch); err != nil {
						t.Fatalf("the stored pass: %v", err)
					}
				}
				deliver()
				wantHead("the delivery pass", tc.state, listed, tc.state != "open" && tc.commits == 1)
				wantDelivery("the delivery pass", listed)
				settled := "merged"
				if tc.state == "closed" {
					settled = "closed"
				}
				pass()
				wantHead("the next pass", settled, issue, true)
				wantDelivery("the next pass", issue)
				before := reads()
				pass()
				if got := reads() - before; got != 0 {
					t.Errorf("a settled pass made %d reads of #%d, want none", got, number)
				}
				wantHead("a settled pass", settled, issue, true)
				wantDelivery("a settled pass", issue)
			})
		}
	}
}

func TestADeliveryWhoseHeadIsAnotherPullRequestWaits(t *testing.T) {
	t.Parallel()
	const number = 2401
	for _, tc := range append([]deliveredHead{
		{name: "a merged head read through a fork", state: "merged", held: "read_via = '" + forkRepo + "'"},
		{name: "a parent's merged head kept under the fork", state: "merged", held: "held_repository_id = pull_repository_id"},
	}, unmergedHeads...) {
		for _, ids := range []struct{ name, set string }{
			{"every id", "pull_repository_id = 1, pull_request_id = 1"},
			{"the repository id alone", "pull_repository_id = 1, pull_request_id = null"},
			{"the pull request id alone", "pull_repository_id = null, pull_request_id = 1"},
		} {
			for _, partial := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %s, partial %t", tc.name, ids.name, partial), func(t *testing.T) {
					t.Parallel()
					r := serveRenamedPull(t, number)
					if tc.held != "" {
						r.storeHead()
						r.setHead(tc.held)
					} else {
						r.storeUnmergedHead(tc.state, tc.incomplete)
					}
					r.setHead(ids.set)
					r.storeDelivery(partial, "")
					stored, moves := readHead(t, r.ctx, r.pool, gadgetsRepo, number), r.moves()
					r.refusedUntil(partial, "", func() {
						if head := readHead(t, r.ctx, r.pool, gadgetsRepo, number); !reflect.DeepEqual(head, stored) {
							t.Errorf("the refused answers left #%d's head %+v, want %+v", number, head, stored)
						}
						if got := r.moves(); !sameCounts(got, moves) {
							t.Errorf("the refused answers left %v attribution events, want %v", got, moves)
						}
						r.holdAnsweredIDs()
					})
					mergeCommit := ""
					if partial {
						mergeCommit = firstSourceMerge(number)
					}
					r.wantHead("the accepted answer", "merged", true)
					r.wantSettled(mergeCommit)
				})
			}
		}
	}
}

func TestARecordedRepositoryIDIdentifiesARenamedDeliveryWithoutItsMergeFacts(t *testing.T) {
	t.Parallel()
	const number = 2394
	for _, partial := range []bool{true, false} {
		t.Run("partial "+strconv.FormatBool(partial), func(t *testing.T) {
			t.Parallel()
			r := serveRenamedPull(t, number)
			r.facts["created_at"] = "2026-11-20T08:00:00Z"
			r.storeDelivery(partial, firstSourceMerge(number+1))
			r.rename()
			pass, want, mergeCommit := r.backfill, renamedReads{pulls: 1, commits: 1}, firstSourceMerge(number+1)
			if partial {
				pass, want, mergeCommit = r.complete, renamedReads{pulls: 1, commits: 2}, firstSourceMerge(number)
			}
			if got := r.readsOf(pass); got != want {
				t.Errorf("the pass made %+v reads, want %+v", got, want)
			}
			r.stored()
			r.wantSettled(mergeCommit)
		})
	}
}

func TestStoredEvidenceIdentifiesAPullRequestUnderAnotherNameInOrder(t *testing.T) {
	t.Parallel()
	const number, spelling = 2395, "Acme/Gadgets"
	mergeCommit, another := firstSourceMerge(number), firstSourceMerge(number+1)
	const noIDs = "pull_repository_id = null, pull_request_id = null"
	for _, tc := range []struct {
		name  string
		store func(*renamedDelivery)
		want  bool
	}{
		{"the held ids before another recorded repository id and another merge commit", func(r *renamedDelivery) {
			r.storeHead()
			r.change(1, `update project_repository_ids set repository_id = repository_id + 1 where repo = $1`, gadgetsRepo)
			r.storeDelivery(false, another)
		}, true},
		{"one matching repository id before another recorded repository id and another merge commit", func(r *renamedDelivery) {
			r.storeHead()
			r.setHead("pull_request_id = null")
			r.change(1, `update project_repository_ids set repository_id = repository_id + 1 where repo = $1`, gadgetsRepo)
			r.storeDelivery(false, another)
		}, true},
		{"one matching pull request id before another recorded repository id and another merge commit", func(r *renamedDelivery) {
			r.storeHead()
			r.setHead("pull_repository_id = null")
			r.change(1, `update project_repository_ids set repository_id = repository_id + 1 where repo = $1`, gadgetsRepo)
			r.storeDelivery(false, another)
		}, true},
		{"another pull request id alone before the recorded repository id and the merge commit", func(r *renamedDelivery) {
			r.storeHead()
			r.setHead("pull_repository_id = null, pull_request_id = pull_request_id + 1")
			r.storeDelivery(false, mergeCommit)
		}, false},
		{"the merge commit where the recorded repository id is null", func(r *renamedDelivery) {
			r.change(1, `update project_repository_ids set repository_id = null where repo = $1`, gadgetsRepo)
			r.storeDelivery(false, mergeCommit)
		}, true},
		{"the merge commit of every delivery spelling", func(r *renamedDelivery) {
			r.forgetRepositoryID(1)
			r.storeDelivery(false, mergeCommit)
			r.copyDeliveryRow(number, spelling)
		}, true},
		{"another merge commit under one delivery spelling", func(r *renamedDelivery) {
			r.forgetRepositoryID(1)
			r.storeDelivery(false, mergeCommit)
			r.copyDeliveryRow(number, spelling)
			r.change(1, `update delivery_pull_requests set merge_commit_sha = $3 where repo = $1 and number = $2`, spelling, number, another)
		}, false},
		{"another merge commit in the delivery though the stored head commit matches", func(r *renamedDelivery) {
			r.storeHead()
			r.setHead(noIDs)
			r.forgetRepositoryID(1)
			r.storeDelivery(false, another)
		}, false},
		{"the stored head commit where no delivery is stored", func(r *renamedDelivery) {
			r.storeHead()
			r.setHead(noIDs)
			r.forgetRepositoryID(1)
		}, true},
		{"another stored head commit where no delivery is stored", func(r *renamedDelivery) {
			r.storeHead()
			r.setHead(noIDs+", head_sha = $3", firstSourceHead(number+1))
			r.forgetRepositoryID(1)
		}, false},
		{"another head commit under one head spelling where no delivery is stored", func(r *renamedDelivery) {
			r.storeHead()
			r.setHead(noIDs)
			r.copyHeadOfNextPull(spelling)
			r.change(1, `update pull_request_heads set head_sha = $3 where repo = $1 and number = $2`, spelling, number, firstSourceHead(number+1))
			r.forgetRepositoryID(1)
		}, false},
		{"nothing stored", func(r *renamedDelivery) { r.forgetRepositoryID(1) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := serveRenamedPull(t, number)
			tc.store(r)
			payload := pullRequestPayload{ID: testPullRequestID(gadgetsRepo, number), Number: number, MergeCommitSHA: &mergeCommit}
			payload.Base.Repo.ID, payload.Base.Repo.FullName = testRepositoryID(gadgetsRepo), renamedGadgetsRepo
			payload.Head.SHA = firstSourceHead(number)
			if got, err := identifiesPullRequest(r.ctx, r.pool, gadgetsRepo, gadgetsRepo, number, payload); err != nil || got != tc.want {
				t.Errorf("identified = %t, %v; want %t", got, err, tc.want)
			}
		})
	}
}

func TestAMergeMatchesByItsCommitThenByItsTimes(t *testing.T) {
	t.Parallel()
	created, merged := firstSourceMerged.Add(-time.Hour), firstSourceMerged
	mergeCommit, another, empty := firstSourceMerge(7), firstSourceMerge(8), ""
	answer := pullRequestPayload{CreatedAt: created, MergedAt: &merged, MergeCommitSHA: &mergeCommit}
	noMergeCommit, noCreation := answer, answer
	noMergeCommit.MergeCommitSHA, noCreation.CreatedAt = nil, time.Time{}
	for _, tc := range []struct {
		name   string
		row    DeliveryPullRequest
		answer pullRequestPayload
		want   bool
	}{
		{"the merge commit though the times differ", DeliveryPullRequest{MergeCommitSHA: &mergeCommit, CreatedAt: &merged, MergedAt: &created}, answer, true},
		{"another merge commit though the times are equal", DeliveryPullRequest{MergeCommitSHA: &another, CreatedAt: &created, MergedAt: &merged}, answer, false},
		{"no merge commit in the answer though the times are equal", DeliveryPullRequest{MergeCommitSHA: &mergeCommit, CreatedAt: &created, MergedAt: &merged}, noMergeCommit, false},
		{"the times where the stored merge commit is empty", DeliveryPullRequest{MergeCommitSHA: &empty, CreatedAt: &created, MergedAt: &merged}, answer, true},
		{"another creation time", DeliveryPullRequest{CreatedAt: &merged, MergedAt: &merged}, answer, false},
		{"no creation time in the row or the answer", DeliveryPullRequest{CreatedAt: &time.Time{}, MergedAt: &merged}, noCreation, false},
		{"no merge time in the row", DeliveryPullRequest{CreatedAt: &created}, answer, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := sameMerge(tc.row, tc.answer); got != tc.want {
				t.Errorf("the merge matches = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestARefusedPartialDeliveryWithStoredInputsWaits(t *testing.T) {
	t.Parallel()
	const number = 2396
	r := serveRenamedPull(t, number)
	r.storeHead()
	storeFirstSourceDelivery(t, r.ctx, r.pool, number, *r.pull, &r.issues.own)
	r.change(1, `update delivery_pull_requests set partial = true where repo = $1 and number = $2`, gadgetsRepo, number)
	r.setHead("pull_request_id = pull_request_id + 1")
	r.rename()
	if got, want := r.readsOf(r.complete), (renamedReads{pulls: 1, commits: 1}); got != want {
		t.Errorf("the refused completion made %+v reads, want %+v", got, want)
	}
	if row := r.row(); !row.partial || !row.waiting {
		t.Errorf("the refused completion left %+v, want it partial and waiting", row)
	}
	if got := r.readsOf(r.complete); got != (renamedReads{}) {
		t.Errorf("before the retry the next pass made %+v reads, want none", got)
	}
}

func TestAnUnprovedRenamedDeliveryIsProvedFromItsStoredKeys(t *testing.T) {
	t.Parallel()
	const number = 2397
	r := serveRenamedPull(t, number)
	r.storeHead()
	storeFirstSourceDelivery(t, r.ctx, r.pool, number, *r.pull, &r.issues.own)
	r.rename()
	if got, want := r.readsOf(r.backfill), (renamedReads{pulls: 1}); got != want {
		t.Errorf("the backfill made %+v reads, want %+v", got, want)
	}
	if n := count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests
		where repo = $1 and number = $2 and attribution_keys_version = $3 and attribution_keys_head = $4`,
		gadgetsRepo, number, wholeHistoryKeysVersion, firstSourceHead(number)); n != 1 {
		t.Errorf("%d deliveries of #%d hold the whole history's proof, want 1", n, number)
	}
	if got := r.readsOf(r.backfill); got != (renamedReads{}) {
		t.Errorf("the pass after the proof made %+v reads, want none", got)
	}
}
