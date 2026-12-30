package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const factsRepo = "acme/widgets"

func factSHA(n int) string { return fmt.Sprintf("%040x", n) }

type factsCompare func(base, head string) (status int, comparison string)

type factsRig struct {
	t          *testing.T
	ctx        context.Context
	pool       *store.Pool
	intake     *Intake
	registry   *metrics.Registry
	logs       func() []map[string]any
	pullsReads atomic.Int64
	mu         sync.Mutex
	asked      []string
}

func newFactsRig(t *testing.T, settler ResultsSettler, answer factsCompare) *factsRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	r := &factsRig{t: t, ctx: ctx, pool: pool, registry: metrics.New()}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, req *http.Request) {
		basehead := req.PathValue("basehead")
		r.mu.Lock()
		r.asked = append(r.asked, basehead)
		r.mu.Unlock()
		base, head, _ := strings.Cut(basehead, "...")
		status, comparison := http.StatusOK, "ahead"
		if answer != nil {
			status, comparison = answer(base, head)
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			return
		}
		mustEncode(t, w, map[string]any{"status": comparison})
	})
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		r.pullsReads.Add(1)
		mustEncode(t, w, []any{})
	})
	r.logs = captureIntakeLogs(t)
	tuning := tuningFor(t)
	WithResultsWriterBound(r.registry)(tuning)
	if settler != nil {
		WithResultsSettler(settler)(tuning)
	}
	r.intake = newIntake(tuning, nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	return r
}

func factsRepository(defaultBranch string, pushedAt time.Time) map[string]any {
	repository := map[string]any{"name": "widgets", "full_name": factsRepo, "owner": map[string]any{"login": "acme"}}
	if defaultBranch != "" {
		repository["default_branch"] = defaultBranch
	}
	if !pushedAt.IsZero() {
		repository["pushed_at"] = pushedAt.Unix()
	}
	return repository
}

func (r *factsRig) envelope(event string, body map[string]any) contracts.Envelope {
	r.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		r.t.Fatalf("encode the %s body: %v", event, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		r.t.Fatalf("decode the %s body: %v", event, err)
	}
	delivery := testID(r.t)
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: event, Delivery: delivery, Body: decoded, EventID: "event-" + delivery, TraceID: "trace-" + delivery,
		BodyProjection: string(raw),
	}, "@legion")
	if len(items) != 1 {
		r.t.Fatalf("a %s delivery makes %d envelopes, want 1", event, len(items))
	}
	return items[0]
}

func (r *factsRig) route(envelope contracts.Envelope) string {
	r.t.Helper()
	if _, err := r.intake.route(r.ctx, nil, &envelope); err != nil {
		r.t.Fatalf("route the %s envelope: %v; want it handled, for acknowledgement", envelope.Topic, err)
	}
	return envelope.SourceEventID
}

func dropPayloadField(t *testing.T, envelope *contracts.Envelope, field string) {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatalf("decode the payload: %v", err)
	}
	delete(payload, field)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the payload: %v", err)
	}
	envelope.Payload = string(raw)
}

type factsPush struct {
	branch, before, after, defaultBranch string
	forced, withoutBody                  bool
	commits                              []string
	pushedAt                             time.Time
}

func (r *factsRig) push(p factsPush) string {
	r.t.Helper()
	commits := make([]any, len(p.commits))
	for i, sha := range p.commits {
		commits[i] = map[string]any{"id": sha, "message": "the work", "added": []any{}, "removed": []any{}, "modified": []any{}}
	}
	envelope := r.envelope("push", map[string]any{
		"ref": "refs/heads/" + p.branch, "before": p.before, "after": p.after, "forced": p.forced,
		"created": false, "deleted": false, "compare": "https://github.com/acme/widgets/compare/" + p.before + "..." + p.after,
		"pusher": map[string]any{"name": "octocat"}, "sender": map[string]any{"login": "octocat"},
		"head_commit": map[string]any{"id": p.after, "message": "the work"},
		"commits":     commits,
		"repository":  factsRepository(p.defaultBranch, p.pushedAt),
	})
	if p.withoutBody {
		envelope.GithubEvent, envelope.GithubBody = "", ""
	}
	return r.route(envelope)
}

type factsPull struct {
	issue, action                                   string
	number                                          int
	head, headRef, base, mergeCommit, defaultBranch string
	merged                                          bool
}

func (r *factsRig) pullRequestEnvelope(p factsPull) contracts.Envelope {
	r.t.Helper()
	state, mergedAt := "open", any(nil)
	if p.action == "closed" {
		state = "closed"
	}
	if p.merged {
		mergedAt = "2026-03-01T10:00:00Z"
	}
	return r.envelope("pull_request", map[string]any{
		"action": p.action, "number": p.number,
		"repository": factsRepository(p.defaultBranch, time.Time{}),
		"sender":     map[string]any{"login": "octocat"},
		"pull_request": map[string]any{
			"number": p.number, "title": p.issue + " the work", "body": "",
			"html_url": "https://github.com/acme/widgets/pull/" + strconv.Itoa(p.number),
			"user":     map[string]any{"login": "octocat"}, "state": state, "draft": false,
			"merged": p.merged, "merged_at": mergedAt, "merge_commit_sha": p.mergeCommit,
			"updated_at": "2026-03-01T10:00:00Z",
			"head":       map[string]any{"sha": p.head, "ref": p.headRef, "repo": map[string]any{"full_name": factsRepo}},
			"base":       map[string]any{"ref": p.base, "sha": factSHA(1), "repo": map[string]any{"full_name": factsRepo}},
		},
	})
}

func (r *factsRig) tipOf(branch string) string {
	r.t.Helper()
	var tip string
	err := r.pool.QueryRow(r.ctx, `select tip from branch_tips where repo = $1 and branch = $2`, factsRepo, branch).Scan(&tip)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		r.t.Fatalf("read the stored tip of %s: %v", branch, err)
	}
	return tip
}

func (r *factsRig) comparedTipOf(branch, sha string) string {
	r.t.Helper()
	var tip *string
	if err := r.pool.QueryRow(r.ctx, `
		select compared_tip from branch_commit_reads where repo = $1 and branch = $2 and sha = $3
	`, factsRepo, branch, sha).Scan(&tip); err != nil {
		r.t.Fatalf("read the tip %s's answer about %.7s was read at: %v", branch, sha, err)
	}
	if tip == nil {
		return ""
	}
	return *tip
}

func (r *factsRig) storeNo(branch, sha, tip string) {
	r.t.Helper()
	if err := RecordCommitOnBranch(r.ctx, r.pool, factsRepo, branch, sha, false, tip, time.Now().Add(-time.Hour)); err != nil {
		r.t.Fatalf("store that %s at %.7s does not hold %.7s: %v", branch, tip, sha, err)
	}
}

func (r *factsRig) compares() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	asked := slices.Clone(r.asked)
	slices.Sort(asked)
	return asked
}

func (r *factsRig) onBranch(branch, sha string, want OnBranchFact) EarlierRead {
	r.t.Helper()
	return requireOnBranch(r.t, r.ctx, r.pool, factsRepo, branch, sha, want)
}

func (r *factsRig) boundLines() []map[string]any {
	var lines []map[string]any
	for _, record := range r.logs() {
		if record["msg"] == ResultsWriterBoundMessage {
			lines = append(lines, record)
		}
	}
	return lines
}

func (r *factsRig) boundCount() string {
	text := string(r.registry.Text("envoy_dispatch_results_writer_bound_total"))
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, `envoy_dispatch_results_writer_bound_total{writer="intake"} `) {
			return strings.TrimPrefix(line, `envoy_dispatch_results_writer_bound_total{writer="intake"} `)
		}
	}
	return "0"
}

func (r *factsRig) storeMergedHead(issue string, number int, headRef, base, mergeCommit string) {
	r.t.Helper()
	merged := time.Date(2026, 2, 1, 10, number%60, 0, 0, time.UTC)
	head := PullRequestHead{
		Repo: factsRepo, Number: number, HeadSHA: factSHA(0x9000 + number), HeadRef: headRef, BaseRef: base,
		State: "merged", AttributionSource: "branch", AttributionComplete: true,
		EventAt: &merged, MergeCommitSHA: mergeCommit, MergedAt: &merged,
	}
	if issue != "" {
		head.IssueKey = &issue
	}
	if err := UpsertPullRequestHead(r.ctx, r.pool, nil, head); err != nil {
		r.t.Fatalf("store the merged #%d: %v", number, err)
	}
}

func TestAPullRequestEventRecordsTheDefaultBranch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		inPayload bool
	}{
		{name: "from its payload", inPayload: true},
		{name: "from its body where the payload names none", inPayload: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newFactsRig(t, nil, nil)
			issue := seedHeadIssue(t, r.ctx, r.pool, 70)
			envelope := r.pullRequestEnvelope(factsPull{
				issue: issue, action: "opened", number: 70, head: factSHA(0x70), headRef: "legion/" + issue, base: "main",
				defaultBranch: "trunk",
			})
			if !row.inPayload {
				dropPayloadField(t, &envelope, "default_branch")
			}
			r.route(envelope)
			stored, found, err := StoredDefaultBranch(r.ctx, r.pool, factsRepo)
			if err != nil || !found || stored.Branch != "trunk" {
				t.Fatalf("the stored default branch of %s after #70's opened event = %+v, %v, %v; want trunk, which the event names", factsRepo, stored, found, err)
			}
		})
	}
}

func TestAPushRecordsItsTipAndItsListsCommitsOnTheDefaultBranch(t *testing.T) {
	t.Parallel()
	r := newFactsRig(t, nil, nil)
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	before, first, second := factSHA(0x100), factSHA(0x101), factSHA(0x102)
	r.push(factsPush{branch: "main", before: before, after: second, commits: []string{first, second}, defaultBranch: "main", pushedAt: at})
	if stored, found, err := StoredDefaultBranch(r.ctx, r.pool, factsRepo); err != nil || !found || stored.Branch != "main" {
		t.Fatalf("the stored default branch after a push = %+v, %v, %v; want main, which the push names", stored, found, err)
	}
	if tip := r.tipOf("main"); tip != second {
		t.Fatalf("the stored tip of main after the push to %.7s = %q, want %.7s", second, tip, second)
	}
	r.onBranch("main", first, OnBranchYes)
	r.onBranch("main", second, OnBranchYes)
	r.onBranch("main", before, OnBranchNone)

	feature, featureTip := factSHA(0x110), factSHA(0x111)
	r.push(factsPush{branch: "feature", before: before, after: featureTip, commits: []string{feature, featureTip}, defaultBranch: "main", pushedAt: at})
	if tip := r.tipOf("feature"); tip != featureTip {
		t.Fatalf("the stored tip of feature after its push = %q, want %.7s", tip, featureTip)
	}
	r.onBranch("feature", feature, OnBranchNone)
	r.onBranch("main", feature, OnBranchNone)

	third := factSHA(0x103)
	r.push(factsPush{branch: "main", before: second, after: third, commits: []string{third}, defaultBranch: "main", pushedAt: at.Add(time.Minute), withoutBody: true})
	if tip := r.tipOf("main"); tip != third {
		t.Fatalf("the stored tip of main after a push that carries no body = %q, want %.7s: the payload names the tip", tip, third)
	}
	if asked := r.compares(); len(asked) != 0 {
		t.Fatalf("the pushes asked GitHub %v, want nothing: no stored no was stale", asked)
	}
}

func TestAPushSettlesAStoredNoFromItsCommitList(t *testing.T) {
	t.Parallel()
	r := newFactsRig(t, nil, nil)
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	tip0, listed, absent, tip1 := factSHA(0x200), factSHA(0x201), factSHA(0x202), factSHA(0x203)
	mustRecordTip(t, r.ctx, r.pool, factsRepo, "release", tip0, at)
	r.storeNo("release", listed, tip0)
	r.storeNo("release", absent, tip0)
	r.push(factsPush{branch: "release", before: tip0, after: tip1, commits: []string{listed, tip1}, defaultBranch: "main", pushedAt: at.Add(time.Minute)})
	r.onBranch("release", listed, OnBranchYes)
	if tip := r.tipOf("release"); tip != tip1 {
		t.Fatalf("the stored tip of release = %q, want %.7s", tip, tip1)
	}
	if compared := r.comparedTipOf("release", absent); compared != tip1 {
		t.Fatalf("the no of %.7s is read at %q, want %.7s: the list of a push from its tip settles it there", absent, compared, tip1)
	}
	r.onBranch("release", absent, OnBranchNo)
	if asked := r.compares(); len(asked) != 0 {
		t.Fatalf("the push asked GitHub %v, want nothing: its whole list settles both nos", asked)
	}
}

func TestAForcedPushComparesEachStoredNoAtIntake(t *testing.T) {
	t.Parallel()
	tip0, held, notHeld, tip1 := factSHA(0x300), factSHA(0x301), factSHA(0x302), factSHA(0x303)
	r := newFactsRig(t, nil, func(base, head string) (int, string) {
		if base == tip1 && head == held {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "ahead"
	})
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	mustRecordTip(t, r.ctx, r.pool, factsRepo, "release", tip0, at)
	r.storeNo("release", held, tip0)
	r.storeNo("release", notHeld, tip0)
	r.push(factsPush{branch: "release", before: tip0, after: tip1, forced: true, commits: []string{held, tip1}, defaultBranch: "main", pushedAt: at.Add(time.Minute)})
	want := []string{tip1 + "..." + held, tip1 + "..." + notHeld}
	if asked := r.compares(); !slices.Equal(asked, want) {
		t.Fatalf("the forced push asked GitHub %v, want %v: a forced push's list proves nothing about the stored nos", asked, want)
	}
	r.onBranch("release", held, OnBranchYes)
	r.onBranch("release", notHeld, OnBranchNo)
	if compared := r.comparedTipOf("release", notHeld); compared != tip1 {
		t.Fatalf("the no of %.7s is read at %q, want the pushed tip %.7s", notHeld, compared, tip1)
	}
}

func TestALatePushIsSettledAgainstTheStoredTip(t *testing.T) {
	t.Parallel()
	tipA, tipB, tipC, stale, kept := factSHA(0x400), factSHA(0x401), factSHA(0x402), factSHA(0x403), factSHA(0x404)
	r := newFactsRig(t, nil, nil)
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	r.push(factsPush{branch: "main", before: tipA, after: tipC, forced: true, commits: []string{kept, tipC}, defaultBranch: "main", pushedAt: at.Add(2 * time.Minute)})
	r.onBranch("main", kept, OnBranchYes)
	r.storeNo("main", stale, tipA)
	r.push(factsPush{branch: "main", before: tipA, after: tipB, commits: []string{tipB}, defaultBranch: "main", pushedAt: at.Add(time.Minute)})
	if tip := r.tipOf("main"); tip != tipC {
		t.Fatalf("the stored tip of main after the late push = %q, want %.7s: a late push moves no tip", tip, tipC)
	}
	want := []string{tipC + "..." + stale}
	if asked := r.compares(); !slices.Equal(asked, want) {
		t.Fatalf("the late push asked GitHub %v, want %v: its list holds from its own tip, not the stored one, so the stale no is compared at the stored tip", asked, want)
	}
	r.onBranch("main", stale, OnBranchNo)
	r.onBranch("main", kept, OnBranchYes)
	r.onBranch("main", tipB, OnBranchYes)
}

func TestACutPushListComparesAtIntake(t *testing.T) {
	t.Parallel()
	tip0, tip1, no := factSHA(0x500), factSHA(0x501), factSHA(0x502)
	r := newFactsRig(t, nil, func(base, head string) (int, string) { return http.StatusOK, "behind" })
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	mustRecordTip(t, r.ctx, r.pool, factsRepo, "main", tip0, at)
	r.storeNo("main", no, tip0)
	commits := []string{no}
	for n := 1; len(commits) < 2048; n++ {
		commits = append(commits, factSHA(0x10000+n))
	}
	r.push(factsPush{branch: "main", before: tip0, after: tip1, commits: commits, defaultBranch: "main", pushedAt: at.Add(time.Minute)})
	want := []string{tip1 + "..." + no}
	if asked := r.compares(); !slices.Equal(asked, want) {
		t.Fatalf("the push of 2,048 commits asked GitHub %v, want %v: GitHub cuts a push's list at 2,048, so it proves nothing", asked, want)
	}
	r.onBranch("main", no, OnBranchYes)
}

func TestAPushPastTwentyReadsStoresTheRestUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		nos, unread int
	}{
		{nos: 25, unread: 5},
		{nos: 20, unread: 0},
	} {
		t.Run(fmt.Sprintf("%d stored nos", row.nos), func(t *testing.T) {
			t.Parallel()
			r := newFactsRig(t, nil, nil)
			at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
			tip0, tip1 := factSHA(0x600), factSHA(0x601)
			mustRecordTip(t, r.ctx, r.pool, factsRepo, "release", tip0, at)
			nos := make([]string, row.nos)
			for i := range nos {
				nos[i] = factSHA(0x700 + i)
				r.storeNo("release", nos[i], tip0)
			}
			delivery := r.push(factsPush{branch: "release", before: tip0, after: tip1, forced: true, commits: []string{tip1}, defaultBranch: "main", pushedAt: at.Add(time.Minute)})
			if asked := r.compares(); len(asked) != row.nos-row.unread {
				t.Fatalf("the push asked GitHub %d compares, want %d: one event makes at most 20 reads", len(asked), row.nos-row.unread)
			}
			var unread int
			for _, sha := range nos {
				got, read, err := StoredOnBranch(r.ctx, r.pool, factsRepo, "release", sha)
				switch {
				case err != nil:
					t.Fatalf("read whether release holds %.7s: %v", sha, err)
				case got == OnBranchUnread:
					unread++
					if read.Reason != UnreadReadBound || read.By != delivery || read.Cause != "" {
						t.Fatalf("the unread row of %.7s = %+v, want reason read_bound, by the delivery %s, and no failure", sha, read, delivery)
					}
				case got != OnBranchNo:
					t.Fatalf("StoredOnBranch(release, %.7s) = %v, want a no at the pushed tip or unread", sha, got)
				}
			}
			if unread != row.unread {
				t.Fatalf("%d stored nos are unread after the push, want %d", unread, row.unread)
			}
			lines := r.boundLines()
			if row.unread == 0 {
				if len(lines) != 0 || r.boundCount() != "0" {
					t.Fatalf("a push of %d reads logged %v and counted %s bounds, want none", row.nos, lines, r.boundCount())
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("the push logged %d lines %q, want one", len(lines), ResultsWriterBoundMessage)
			}
			line := lines[0]
			if line["writer"] != "intake" || line["delivery_id"] != delivery || line["repo"] != factsRepo || line["branch"] != "release" || line["unread"] != float64(row.unread) {
				t.Fatalf("the bound line = %v, want writer intake, delivery_id %s, repo %s, branch release and unread %d", line, delivery, factsRepo, row.unread)
			}
			if count := r.boundCount(); count != "1" {
				t.Fatalf(`envoy_dispatch_results_writer_bound_total{writer="intake"} = %s, want 1`, count)
			}
		})
	}
}

func TestALatePushNeverComparesAgainstItsOwnAfter(t *testing.T) {
	t.Parallel()
	tipA, tipB, tipC, x, z := factSHA(0x800), factSHA(0x801), factSHA(0x802), factSHA(0x803), factSHA(0x804)
	r := newFactsRig(t, nil, nil)
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	r.push(factsPush{branch: "main", before: tipA, after: tipC, forced: true, defaultBranch: "main", pushedAt: at.Add(2 * time.Minute)})
	r.storeNo("main", x, tipA)
	r.storeNo("main", z, tipA)
	r.push(factsPush{branch: "main", before: tipA, after: tipB, commits: []string{tipB}, defaultBranch: "main", pushedAt: at.Add(time.Minute)})
	for _, basehead := range r.compares() {
		if strings.HasPrefix(basehead, tipB+"...") {
			t.Fatalf("the late push asked GitHub compare/%s: it compared against its own after, which is not the stored tip", basehead)
		}
	}
	for _, sha := range []string{x, z} {
		if compared := r.comparedTipOf("main", sha); compared != tipC {
			t.Fatalf("the answer about %.7s is read at %q, want the stored tip %.7s", sha, compared, tipC)
		}
	}
	r.onBranch("main", tipB, OnBranchYes)
	if tip := r.tipOf("main"); tip != tipC {
		t.Fatalf("the stored tip of main = %q, want %.7s", tip, tipC)
	}
}

func TestAPushWhoseComparisonFailsStoresTheTipAndAnUnreadRow(t *testing.T) {
	t.Parallel()
	tip0, tip1, no := factSHA(0x900), factSHA(0x901), factSHA(0x902)
	r := newFactsRig(t, nil, func(string, string) (int, string) { return http.StatusBadGateway, "" })
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	mustRecordTip(t, r.ctx, r.pool, factsRepo, "release", tip0, at)
	r.storeNo("release", no, tip0)
	delivery := r.push(factsPush{branch: "release", before: tip0, after: tip1, forced: true, commits: []string{tip1}, defaultBranch: "main", pushedAt: at.Add(time.Minute)})
	if tip := r.tipOf("release"); tip != tip1 {
		t.Fatalf("the stored tip of release after a push whose compare failed = %q, want %.7s", tip, tip1)
	}
	read := r.onBranch("release", no, OnBranchUnread)
	if read.Reason != UnreadReadFailed || read.By != delivery || read.Cause == "" {
		t.Fatalf("the unread row of %.7s = %+v, want reason read_failed, by the delivery %s, with the failure", no, read, delivery)
	}
	if compared := r.comparedTipOf("release", no); compared != tip1 {
		t.Fatalf("the unread row of %.7s is to be read at %q, want the pushed tip %.7s", no, compared, tip1)
	}
}

func TestAPushListSettlesAMergeHoldOnlyAsYes(t *testing.T) {
	t.Parallel()
	r := newFactsRig(t, nil, nil)
	merge, unlisted, plain, before, after := factSHA(0xa00), factSHA(0xa01), factSHA(0xa02), factSHA(0xa03), factSHA(0xa04)
	r.storeMergedHead("", 80, "legion/HEAD-80", "main", merge)
	r.storeMergedHead("", 81, "legion/HEAD-81", "main", unlisted)
	r.push(factsPush{branch: "main", before: before, after: after, commits: []string{merge, plain, after}, defaultBranch: "main",
		pushedAt: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)})
	if answer, found, err := StoredCommitHolds(r.ctx, r.pool, factsRepo, after, merge); err != nil || !found || answer != Holds {
		t.Fatalf("StoredCommitHolds(%.7s, %.7s) = %v, %v, %v; want holds: the push lists the merge commit", after, merge, answer, found, err)
	}
	for _, other := range []string{unlisted, plain} {
		if answer, found, err := StoredCommitHolds(r.ctx, r.pool, factsRepo, after, other); err != nil || found {
			t.Fatalf("StoredCommitHolds(%.7s, %.7s) = %v, %v, %v; want no answer: a list proves no no, and %.7s is no stored merge", after, other, answer, found, err, other)
		}
	}
	if asked := r.compares(); len(asked) != 0 {
		t.Fatalf("the push asked GitHub %v, want nothing", asked)
	}
}

func TestAMergeGroupMergeRecordsTheTip(t *testing.T) {
	t.Parallel()
	r := newFactsRig(t, nil, nil)
	group := func(action, reason, head string) contracts.Envelope {
		return r.envelope("merge_group", map[string]any{
			"action": action, "reason": reason,
			"merge_group": map[string]any{
				"head_sha": head, "head_ref": "refs/heads/gh-readonly-queue/main/pr-5-" + head[:7],
				"base_sha": factSHA(0xb00), "base_ref": "refs/heads/main",
			},
			"repository": factsRepository("main", time.Time{}),
			"sender":     map[string]any{"login": "octocat"},
		})
	}
	r.route(group("checks_requested", "", factSHA(0xb01)))
	r.route(group("destroyed", "dequeued", factSHA(0xb02)))
	if tip := r.tipOf("main"); tip != "" {
		t.Fatalf("the stored tip of main after a queued and a dequeued group = %q, want none: neither merged", tip)
	}
	r.route(group("destroyed", "merged", factSHA(0xb03)))
	if tip := r.tipOf("main"); tip != factSHA(0xb03) {
		t.Fatalf("the stored tip of main after a group merged = %q, want its head %.7s", tip, factSHA(0xb03))
	}
}

func TestIssuesBehindALandingWalksToDepthEight(t *testing.T) {
	t.Parallel()
	r := newFactsRig(t, nil, nil)
	var want []string
	for level := 1; level <= 9; level++ {
		issue := seedHeadIssue(t, r.ctx, r.pool, 90+level)
		r.storeMergedHead(issue, 90+level, fmt.Sprintf("side-%d", level), fmt.Sprintf("side-%d", level-1), factSHA(0xc00+level))
		if level <= 8 {
			want = append(want, issue)
		}
	}
	got, err := IssuesBehindALanding(r.ctx, r.pool, factsRepo, "side-0")
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("IssuesBehindALanding(side-0) = %v, %v; want %v: eight levels of landings, nearest first, and not the ninth", got, err, want)
	}

	if err := RecordDefaultBranch(r.ctx, r.pool, factsRepo, "main", time.Now(), "push"); err != nil {
		t.Fatalf("record main as the default branch: %v", err)
	}
	onMain := seedHeadIssue(t, r.ctx, r.pool, 100)
	r.storeMergedHead(onMain, 100, "legion/"+onMain, "main", factSHA(0xc64))
	if got, err := IssuesBehindALanding(r.ctx, r.pool, factsRepo, "main"); err != nil || len(got) != 0 {
		t.Fatalf("IssuesBehindALanding(main) = %v, %v; want none: a merge into the default branch is on it already, whatever lands main elsewhere", got, err)
	}
}

type settleCall struct {
	issue  string
	policy SettlePolicy
	reads  *ReadCap
}

type recordingSettler struct {
	mu        sync.Mutex
	calls     []settleCall
	take      int
	refusedAt int
}

func (s *recordingSettler) Settle(_ context.Context, issue string, policy SettlePolicy, reads *ReadCap) (SettleOutcome, error) {
	s.mu.Lock()
	first := len(s.calls) == 0
	s.calls = append(s.calls, settleCall{issue: issue, policy: policy, reads: reads})
	s.mu.Unlock()
	if first {
		s.refusedAt = -1
		for take := range s.take {
			if !reads.Take() && s.refusedAt < 0 {
				s.refusedAt = take
			}
		}
	}
	return SettleOutcome{Complete: true}, nil
}

func (s *recordingSettler) issues() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	issues := make([]string, len(s.calls))
	for i, call := range s.calls {
		issues[i] = call.issue
	}
	return issues
}

func TestAMergeWaitsForItsDefaultBranchBeforeSettlingResults(t *testing.T) {
	t.Parallel()
	settler := &recordingSettler{}
	r := newFactsRig(t, settler, nil)
	earlier := seedHeadIssue(t, r.ctx, r.pool, 151)
	merge := seedHeadIssue(t, r.ctx, r.pool, 152)
	r.storeMergedHead(earlier, 151, "legion/"+earlier, "main", factSHA(0xd51))
	if err := RecordDefaultBranch(r.ctx, r.pool, factsRepo, "main", time.Time{}, "repository_read"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(r.ctx, `
		alter table repository_default_branches add constraint reject_trunk
			check (default_branch <> 'trunk')
	`); err != nil {
		t.Fatal(err)
	}
	fields := openedForKey(152, merge, factSHA(0xd52))
	fields["action"], fields["merged"], fields["merge_commit_sha"] = "closed", "true", factSHA(0xd53)
	fields["head_ref"], fields["base_ref"], fields["default_branch"] = "main", "trunk", "trunk"
	payload, err := json.Marshal(withTestIDs(fields, factsRepo, 152))
	if err != nil {
		t.Fatal(err)
	}
	envelope := contracts.Envelope{Source: "github", SourceEventID: testID(t), Payload: string(payload), IssuedAt: time.Now().UnixMilli()}
	if _, err := r.intake.route(r.ctx, nil, &envelope); !errors.Is(err, errResultsFactsNotStored) || !strings.Contains(err.Error(), "reject_trunk") {
		t.Fatalf("failed default branch write returned %v, want the Results storage error from reject_trunk", err)
	}
	if head := readHead(t, r.ctx, r.pool, factsRepo, 152); head.IssueKey == nil || *head.IssueKey != merge || head.State != "merged" {
		t.Fatalf("the merge head was %+v, want its credited merged head independently of branch storage", head)
	}
	if got := settler.issues(); len(got) != 0 {
		t.Fatalf("with the old default branch still stored, the merge settled %v, want none until the branch is stored", got)
	}
	if _, err := r.pool.Exec(r.ctx, `alter table repository_default_branches drop constraint reject_trunk`); err != nil {
		t.Fatal(err)
	}
	r.route(envelope)
	if got := settler.issues(); !slices.Equal(got, []string{merge, earlier}) {
		t.Fatalf("after storing the new default branch, the merge settled %v, want [%s %s]", got, merge, earlier)
	}
}

func TestAMergeEventSettlesItsIssueAndTheIssuesBehindIt(t *testing.T) {
	t.Parallel()
	t.Run("a landing of an integration branch", func(t *testing.T) {
		t.Parallel()
		settler := &recordingSettler{take: 21}
		r := newFactsRig(t, settler, nil)
		direct := seedHeadIssue(t, r.ctx, r.pool, 121)
		deeper := seedHeadIssue(t, r.ctx, r.pool, 122)
		landing := seedHeadIssue(t, r.ctx, r.pool, 123)
		bystander := seedHeadIssue(t, r.ctx, r.pool, 124)
		merged := seedHeadIssue(t, r.ctx, r.pool, 125)
		r.storeMergedHead(direct, 121, "legion/"+direct, "integration", factSHA(0xd21))
		r.storeMergedHead(deeper, 122, "legion/"+deeper, "feature", factSHA(0xd22))
		r.storeMergedHead(landing, 123, "feature", "integration", factSHA(0xd23))
		r.storeMergedHead(bystander, 124, "legion/"+bystander, "main", factSHA(0xd24))
		delivery := r.route(r.pullRequestEnvelope(factsPull{
			issue: merged, action: "closed", number: 125, head: factSHA(0xd25), headRef: "integration", base: "main",
			mergeCommit: factSHA(0xd26), defaultBranch: "main", merged: true,
		}))
		if head := readHead(t, r.ctx, r.pool, factsRepo, 125); head.IssueKey == nil || *head.IssueKey != merged || head.State != "merged" {
			t.Fatalf("#125 after its merge event = %+v, want merged and credited to %s", head, merged)
		}
		want := []string{merged, direct, landing, deeper}
		if got := settler.issues(); !slices.Equal(got, want) {
			t.Fatalf("the merge of integration into main settled %v, want %v: its own issue, then the issues behind integration, nearest first", got, want)
		}
		first := settler.calls[0].reads
		for _, call := range settler.calls {
			if call.policy.RefuseOnFailure || call.policy.FailedBy != delivery || call.policy.Writer != "intake" || call.policy.Permit != nil {
				t.Fatalf("the settle of %s ran under %+v, want writer intake, failed by the delivery %s, no refusal and no permit", call.issue, call.policy, delivery)
			}
			if call.reads == nil || call.reads != first {
				t.Fatalf("the settle of %s took the reads %p, want the event's one cap %p", call.issue, call.reads, first)
			}
		}
		if settler.refusedAt != 20 {
			t.Fatalf("the event's cap refused take %d, want the 21st: one event makes at most 20 reads", settler.refusedAt+1)
		}
		lines := r.boundLines()
		if len(lines) != 1 || lines[0]["writer"] != "intake" || lines[0]["delivery_id"] != delivery {
			t.Fatalf("the merge logged %v, want one bound line of writer intake for the delivery %s", lines, delivery)
		}
		if count := r.boundCount(); count != "1" {
			t.Fatalf(`envoy_dispatch_results_writer_bound_total{writer="intake"} = %s, want 1`, count)
		}
	})
	t.Run("a merge from the default branch", func(t *testing.T) {
		t.Parallel()
		settler := &recordingSettler{}
		r := newFactsRig(t, settler, nil)
		onMain := seedHeadIssue(t, r.ctx, r.pool, 131)
		release := seedHeadIssue(t, r.ctx, r.pool, 132)
		r.storeMergedHead(onMain, 131, "legion/"+onMain, "main", factSHA(0xd31))
		r.route(r.pullRequestEnvelope(factsPull{
			issue: release, action: "closed", number: 132, head: factSHA(0xd32), headRef: "main", base: "release",
			mergeCommit: factSHA(0xd33), defaultBranch: "main", merged: true,
		}))
		if got, want := settler.issues(), []string{release}; !slices.Equal(got, want) {
			t.Fatalf("the merge of main into release settled %v, want %v: the issues merged into main are on the default branch already", got, want)
		}
		if lines := r.boundLines(); len(lines) != 0 || r.boundCount() != "0" {
			t.Fatalf("a merge that reached no bound logged %v and counted %s, want none", lines, r.boundCount())
		}
	})
	t.Run("an open pull request's event", func(t *testing.T) {
		t.Parallel()
		settler := &recordingSettler{}
		r := newFactsRig(t, settler, nil)
		issue := seedHeadIssue(t, r.ctx, r.pool, 141)
		r.route(r.pullRequestEnvelope(factsPull{
			issue: issue, action: "opened", number: 141, head: factSHA(0xd41), headRef: "legion/" + issue, base: "main", defaultBranch: "main",
		}))
		if got := settler.issues(); len(got) != 0 {
			t.Fatalf("an opened event settled %v, want nothing: only a merge changes an issue's merge", got)
		}
	})
}

func TestALateHeadAtACoveredCommitBecomesABasisFromItsEvent(t *testing.T) {
	t.Parallel()
	r := newFactsRig(t, nil, nil)
	covered := factSHA(0xe00)
	if err := RecordCommitPullCoverage(r.ctx, r.pool, factsRepo, covered, "read", time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("store the coverage of %.7s: %v", covered, err)
	}
	issue := seedHeadIssue(t, r.ctx, r.pool, 150)
	before, err := HeadsStoredAt(r.ctx, r.pool, factsRepo, []string{covered}, issue, HeadAnswers{})
	if err != nil || len(before[covered]) != 0 {
		t.Fatalf("the heads stored at %.7s before the event = %v, %v; want none", covered, before, err)
	}
	r.route(r.pullRequestEnvelope(factsPull{
		issue: issue, action: "opened", number: 150, head: covered, headRef: "legion/" + issue, base: "main", defaultBranch: "main",
	}))
	coverage, err := StoredCommitPullCoverage(r.ctx, r.pool, factsRepo, []string{covered})
	if err != nil || !coverage[covered].Read {
		t.Fatalf("the coverage of %.7s after the event = %+v, %v; want it still read", covered, coverage, err)
	}
	heads, err := HeadsStoredAt(r.ctx, r.pool, factsRepo, []string{covered}, issue, HeadAnswers{})
	if err != nil {
		t.Fatalf("read the heads stored at %.7s: %v", covered, err)
	}
	if got := heads[covered]; len(got) != 1 || got[0].Number != 150 || got[0].Unattributed {
		t.Fatalf("the heads stored at %.7s, whose coverage was read with no head, = %+v; want #150, attributed to %s, from its event", covered, got, issue)
	}
	if reads := r.pullsReads.Load(); reads != 0 {
		t.Fatalf("the event asked GitHub for the pull requests of a commit %d times, want none", reads)
	}
}
