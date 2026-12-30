//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type coldIntake struct {
	publisher *bus.Client
	sent      int
}

func startColdIntake(t *testing.T, rig *coldRig, githubURL string) *coldIntake {
	t.Helper()
	deps := rig.server(t, func(options *testserver.TestServerOptions) { options.GithubAPIBase = githubURL }).rig.Deps
	return startResultsIntake(t, deps)
}

func startResultsIntake(t *testing.T, deps core.Deps) *coldIntake {
	t.Helper()
	_, uri := testnats.Start(t)
	publisher, err := bus.ConnectOwningStream([]string{uri}, bus.WithName("listener-publisher"))
	if err != nil {
		t.Fatalf("connect the listener's publisher: %v", err)
	}
	testcleanup.Add(t, publisher.Close)
	callers, err := deps.Store.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*bus.Client, error) {
			return bus.Connect([]string{uri}, bus.WithName(name))
		},
		Pool: deps.Store.Pool, Leases: leases, GitHub: deps.GitHub, Broker: deps.Events, Attributor: deps.Attributor,
	}, delivery.WithResultsSettler(api.NewResultsFacts(deps)))
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	testcleanup.Add(t, func() {
		cancel()
		stop()
	})
	testwait.Until(t, "the intake to bind its durable", func() (error, bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err, err == nil && info.PushBound
	})
	return &coldIntake{publisher: publisher}
}

func (i *coldIntake) deliver(t *testing.T, event, topicKind string, body map[string]any) {
	t.Helper()
	body["sender"] = map[string]any{"login": "alice"}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s body: %v", event, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode the %s body: %v", event, err)
	}
	i.sent++
	id := fmt.Sprintf("%s-%d", t.Name(), i.sent)
	projection := string(raw)
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: event, Delivery: id, Body: decoded, EventID: "event-" + id, TraceID: "trace-" + id, BodyProjection: projection,
	}, "@legion")
	if len(envelopes) != 2 {
		t.Fatalf("a %s delivery makes %d envelopes, want 2", event, len(envelopes))
	}
	original, bodyCopy := envelopes[0], envelopes[1]
	owner, name, _ := strings.Cut(coldRepo, "/")
	if want := contracts.GithubSubject(owner, name, topicKind); original.Topic != want {
		t.Fatalf("the %s delivery envelope is on %q, want %q", event, original.Topic, want)
	}
	if want := contracts.GithubSubject(owner, name, contracts.GithubBodyKind); bodyCopy.Topic != want {
		t.Fatalf("the %s body copy is on %q, want %q", event, bodyCopy.Topic, want)
	}
	if original.GithubEvent != event || original.GithubBody != projection {
		t.Fatalf("the %s delivery envelope carries %q of %q, want %q of %q", event, original.GithubBody, original.GithubEvent, projection, event)
	}
	bodyCopy.Topic = original.Topic
	if !reflect.DeepEqual(bodyCopy, original) {
		t.Fatalf("the %s body copy differs from its delivery envelope beyond the topic", event)
	}
	stored, err := i.publisher.PublishAckWithin(testwait.Context(t), original)
	if err != nil {
		t.Fatalf("publish the %s delivery %s: %v", event, id, err)
	}
	testwait.Until(t, "the intake to handle the "+event+" delivery "+id, func() (bool, bool) {
		info, err := i.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return true, err == nil && info.AckFloor.Stream >= stored.Sequence && info.NumAckPending == 0
	})
}

func coldRepositoryBody(pushedAt time.Time) map[string]any {
	owner, name, _ := strings.Cut(coldRepo, "/")
	repository := map[string]any{"id": apitest.TestRepositoryIDOf(coldRepo), "name": name, "full_name": coldRepo, "owner": map[string]any{"login": owner}, "default_branch": coldBranch}
	if !pushedAt.IsZero() {
		repository["pushed_at"] = pushedAt.Unix()
	}
	return repository
}

type coldPush struct {
	branch, before, after string
	commits               []string
	forced                bool
	at                    time.Time
}

func (i *coldIntake) push(t *testing.T, p coldPush) {
	t.Helper()
	commits := make([]any, len(p.commits))
	for index, sha := range p.commits {
		commits[index] = map[string]any{"id": sha, "message": "the work", "added": []any{}, "removed": []any{}, "modified": []any{}}
	}
	i.deliver(t, "push", "push.branch."+p.branch, map[string]any{
		"ref": "refs/heads/" + p.branch, "before": p.before, "after": p.after, "forced": p.forced, "created": false, "deleted": false,
		"compare": "https://github.com/" + coldRepo + "/compare/" + p.before + "..." + p.after,
		"pusher":  map[string]any{"name": "alice"}, "head_commit": map[string]any{"id": p.after, "message": "the work"},
		"commits": commits, "repository": coldRepositoryBody(p.at),
	})
}

func (i *coldIntake) pullRequest(t *testing.T, action string, pull map[string]any) {
	t.Helper()
	i.deliver(t, "pull_request", fmt.Sprintf("pr.%d", pull["number"]), map[string]any{
		"action": action, "number": pull["number"], "pull_request": pull, "repository": coldRepositoryBody(time.Time{}),
	})
}

func coldDefaultBranchAt(t *testing.T, rig *coldRig, tip string, at time.Time) {
	t.Helper()
	ctx, pool := t.Context(), rig.database.Pool
	if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, at, "pull_request"); err != nil {
		t.Fatalf("store the default branch of %s: %v", coldRepo, err)
	}
	if _, accepted, err := delivery.RecordBranchTip(ctx, pool, coldRepo, coldBranch, tip, at); err != nil || !accepted {
		t.Fatalf("store main's tip %s: accepted=%t, %v", tip, accepted, err)
	}
}

func coldNotOnMain(t *testing.T, rig *coldRig, commit, tip string, at time.Time) {
	t.Helper()
	if err := delivery.RecordCommitOnBranch(t.Context(), rig.database.Pool, coldRepo, coldBranch, commit, false, tip, at); err != nil {
		t.Fatalf("store that main at %s does not hold %s: %v", tip, commit, err)
	}
}

func coldHolds(t *testing.T, rig *coldRig, commit, merge string) {
	t.Helper()
	reads := testResultsFactReads(rig.server(t, nil).rig.Deps)
	fact := delivery.MissingFact{Kind: delivery.FactHolds, Repo: coldRepo, Commit: commit, Merge: merge}
	if err := reads.Resolve(t.Context(), fact); err != nil {
		t.Fatalf("store %s: %v", fact, err)
	}
}

func coldOnMainFrom(g *coldGitHub, parents ...string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	sha := g.commitLocked(coldRepo, 0xd1, parents...)
	g.repos[coldRepo].main = append(g.repos[coldRepo].main, sha)
	return sha
}

func coldMergeOpened(t *testing.T, g *coldGitHub, number int) coldPull {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	held := g.repos[coldRepo]
	for index, pull := range held.pulls {
		if pull.number == number {
			pull.merge = g.commitLocked(coldRepo, 0xb1, held.tip(), pull.head)
			pull.at = pull.at.Add(time.Hour)
			held.main = append(held.main, pull.merge)
			held.pulls[index] = pull
			return pull
		}
	}
	t.Fatalf("the stand-in GitHub holds no pull request %d", number)
	return coldPull{}
}

func TestBothRoutesAnswerAMissingFactNotKnownAndWriteNothing(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, openHead: true, afterMerge: true})
	wantUnrecorded := func(issue, block, result, commit, passReason string, cause causeWant) {
		t.Helper()
		stored := parityStored(t, rig.database)
		coldReadEach(t, rig, issue, func(read coldRead) {
			coldNoSends(t, read)
			coldStands(t, read, block, result, commit, "unknown", "not_recorded")
			coldPassStands(t, read, block, "unknown", passReason)
			coldCause(t, read, cause)
			if after := parityStored(t, rig.database); after != stored {
				t.Errorf("%s changed the stored facts (- before, + after):\n%s", read.what, keylessDifference(stored, after))
			}
		})
	}

	unrecorded := rig.github.opened(coldRepo, c.a, 404)
	atU := rig.recordKeyless(t, c.a, "k1", unrecorded.head)
	wantUnrecorded(c.a, "k1", atU, unrecorded.head, "not_recorded", causeWant{dependency: dependencyCommitPulls,
		fields: map[string]any{"repo": coldRepo, "commit": unrecorded.head}})

	forgetColdDefaultBranch(t, rig)
	if _, held, err := delivery.StoredDefaultBranch(t.Context(), rig.database.Pool, coldRepo); err != nil || held {
		t.Fatalf("the default branch of %s is still recorded: held=%t, %v", coldRepo, held, err)
	}
	atC2 := rig.recordKeyless(t, c.b, "k5", c.c2)
	wantUnrecorded(c.b, "k5", atC2, c.c2, "not_recorded", causeWant{dependency: dependencyDefaultBranch, fields: map[string]any{"repo": coldRepo}})

	coldDefaultBranchAt(t, rig, c.m2, time.Now())
	wantUnrecorded(c.b, "k5", atC2, c.c2, "not_placed", causeWant{dependency: dependencyOnBranch,
		fields: map[string]any{"repo": coldRepo, "branch": coldBranch, "commit": c.c2}})
}

func TestBothRoutesUseANoOnlyAfterAPushSettlesIt(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	start := time.Now().Add(-time.Hour)
	coldDefaultBranchAt(t, rig, c.m2, start)
	x, y := rig.github.stray(coldRepo), rig.github.stray(coldRepo)
	for _, commit := range []string{x, y} {
		coldNotOnMain(t, rig, commit, c.m2, start)
	}
	coldHolds(t, rig, x, c.m1)
	atX, atY := rig.recordKeyless(t, c.b, "k6", x), rig.recordKeyless(t, c.b, "k6", y)
	wantAnswers := func(xAnswer, yAnswer, reason, pass, passReason string) {
		t.Helper()
		coldReadEach(t, rig, c.b, func(read coldRead) {
			coldNoSends(t, read)
			coldStands(t, read, "k6", atX, x, xAnswer, reason)
			coldStands(t, read, "k6", atY, y, yAnswer, reason)
			coldPassStands(t, read, "k6", pass, passReason)
		})
	}
	wantAnswers("other_commit", "other_commit", "", "no", "no_result")

	tip := coldOnMainFrom(rig.github, c.m2, x)
	if _, accepted, err := delivery.RecordBranchTip(t.Context(), rig.database.Pool, coldRepo, coldBranch, tip, start.Add(time.Minute)); err != nil || !accepted {
		t.Fatalf("store main's new tip %s: accepted=%t, %v", tip, accepted, err)
	}
	wantAnswers("unknown", "unknown", "not_recorded", "unknown", "not_placed")

	intake := startColdIntake(t, rig, rig.github.counter.URL())
	mark := rig.github.mark()
	intake.push(t, coldPush{branch: coldBranch, before: c.m2, after: tip, commits: []string{x, tip}, at: start.Add(2 * time.Minute)})
	if asked := coldCompares(rig.github.since(mark)); len(asked) != 0 {
		t.Errorf("the intake compared %s, want both answers from the push's own list", coldRequestsText(asked))
	}
	wantAnswers("at_basis", "other_commit", "", "yes", "")
}

func TestBothRoutesUseABranchAnswerTheReconcileRepaired(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	start := time.Now().Add(-time.Hour)
	coldDefaultBranchAt(t, rig, c.m2, start)
	x := rig.github.stray(coldRepo)
	coldNotOnMain(t, rig, x, c.m2, start)
	coldHolds(t, rig, x, c.m1)
	atX := rig.recordKeyless(t, c.b, "k6", x)
	tip := coldOnMainFrom(rig.github, x)

	var answers atomic.Bool
	compare := coldComparePath(coldRepo, tip, x)
	proxy := coldRefusing(t, rig, func(path string) bool { return path == compare && !answers.Load() })
	intake := startColdIntake(t, rig, proxy.url)
	intake.push(t, coldPush{branch: coldBranch, before: c.m2, after: tip, forced: true, at: start.Add(time.Minute)})
	if proxy.took(compare) == 0 {
		t.Fatalf("the intake never compared %s; it asked %s", compare, proxy.text())
	}
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k6", atX, x, "unknown", "read_failed")
		coldPassStands(t, read, "k6", "unknown", "not_placed")
		coldCause(t, read, causeWant{dependency: dependencyOnBranch,
			fields: map[string]any{"repo": coldRepo, "branch": coldBranch, "commit": x}})
	})

	answers.Store(true)
	deps := rig.server(t, func(options *testserver.TestServerOptions) { options.GithubAPIBase = proxy.url }).rig.Deps
	ctx, cancel := context.WithCancel(t.Context())
	leases, stopped := storetest.Leases(t, rig.database.Pool), make(chan struct{})
	pass := delivery.NewReconcile(rig.database.Pool, deps.GitHub, deps.Events, deps.Attributor).FirstPassAtStart()
	go func() {
		defer close(stopped)
		pass.Run(ctx, leases)
	}()
	testwait.Until(t, "the reconcile to leave no results fact unread", func() ([]delivery.MissingFact, bool) {
		unread, err := delivery.ListUnreadResultsFacts(t.Context(), rig.database.Pool, delivery.UnreadResultsFactsPerPass)
		return unread, err == nil && len(unread) == 0
	})
	cancel()
	testwait.Receive(t, "the reconcile to stop", stopped)
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k6", atX, x, "at_basis", "")
		coldPassStands(t, read, "k6", "yes", "")
	})
}

func TestAPushToAnotherBranchChangesNoAnswerOfEitherRoute(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	start := time.Now().Add(-time.Hour)
	coldDefaultBranchAt(t, rig, c.m2, start)
	x := rig.github.stray(coldRepo)
	coldNotOnMain(t, rig, x, c.m2, start)
	atX, atM2 := rig.recordKeyless(t, c.b, "k6", x), rig.recordKeyed(t, c.b, "k5", c.m2)
	answers := func() map[string]map[string]displaymodel.CheckBlock {
		t.Helper()
		read := map[string]map[string]displaymodel.CheckBlock{}
		coldReadEach(t, rig, c.b, func(each coldRead) {
			coldNoSends(t, each)
			coldStands(t, each, "k5", atM2, c.m2, "at_basis", "")
			coldStands(t, each, "k6", atX, x, "other_commit", "")
			coldPassStands(t, each, "k6", "no", "no_result")
			read[each.what] = each.checks
		})
		return read
	}
	before := answers()
	startColdIntake(t, rig, rig.github.counter.URL()).push(t, coldPush{
		branch: "release", before: c.m1, after: x, commits: []string{x}, at: start.Add(time.Minute),
	})
	for what, after := range answers() {
		if !reflect.DeepEqual(before[what], after) {
			t.Errorf("%s answers otherwise after the push to release:\n%+v\nwant\n%+v", what, after, before[what])
		}
	}
	var tip string
	if err := rig.database.Pool.QueryRow(t.Context(), `select tip from branch_tips where repo = $1 and branch = 'release'`, coldRepo).Scan(&tip); err != nil || tip != x {
		t.Fatalf("the intake stored release's tip as %q (%v), want %s", tip, err, x)
	}
}

func TestBothRoutesAnswerAResultWrittenAgainAfterItsPairReadWasRefused(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	rig.recordKeyed(t, c.b, "k6", c.m1)
	proxy := coldRefusingPath(t, rig, coldComparePath(coldRepo, c.m2, c.m1), 1)
	writer := rig.recorder(t, func(options *testserver.TestServerOptions) { options.GithubAPIBase = proxy.url })
	writer.record(t, c.b, "k5", c.m2, "the write of k5's pass at M2 whose compare GitHub answers 502").refused(t)
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		if k5, held := coldCheckOf(t, read, "k5"); held && len(k5.Results) != 0 {
			t.Errorf("%s: k5 holds %+v after the refused write, want no result", read.what, k5.Results)
		}
		coldPassStands(t, read, "k5", "no", "no_result")
	})
	atM2 := writer.record(t, c.b, "k5", c.m2, "the same write once GitHub answers the compare").recorded(t)
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atM2, c.m2, "at_basis", "")
		coldPassStands(t, read, "k5", "yes", "")
	})
}

func TestBothRoutesAnswerAResultRecordedBeforeItsMergeFromTheMergeEvent(t *testing.T) {
	t.Parallel()
	const number = 61
	rig := newColdRig(t)
	issue := rig.issue(t, coldRepo, "Work recorded before its merge event", apitest.AfterMergeChecks)
	open := rig.github.opened(coldRepo, issue, number)
	rig.store(t, open)
	o := coldOnMain(rig.github, coldRepo)
	merged := coldMergeOpened(t, rig.github, number)
	x := coldOnMain(rig.github, coldRepo)
	atO, atX := rig.recordKeyed(t, issue, "k5", o), rig.recordKeyed(t, issue, "k5", x)
	coldReadEach(t, rig, issue, func(read coldRead) {
		coldNoSends(t, read)
		if k5, held := coldCheckOf(t, read, "k5"); held && k5.ComparedNothing != model.ReasonNotMerged {
			t.Errorf("%s: k5 compared with nothing for %q before the merge event, want %s", read.what, k5.ComparedNothing, model.ReasonNotMerged)
		}
	})

	intake := startColdIntake(t, rig, rig.github.counter.URL())
	mark := rig.github.mark()
	intake.pullRequest(t, "closed", merged.answer())
	compared := map[string]int{}
	for _, request := range coldCompares(rig.github.since(mark)) {
		compared[request.Path]++
	}
	for _, commit := range []string{o, x} {
		if pair := coldComparePath(coldRepo, commit, merged.merge); compared[pair] != 1 {
			t.Errorf("the merge event compared %s %d times, want once; it compared %v", pair, compared[pair], compared)
		}
	}
	coldReadEach(t, rig, issue, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atX, x, "at_basis", "")
		coldStands(t, read, "k5", atO, o, "other_commit", "")
		coldPassStands(t, read, "k5", "yes", "")
	})
}

type coldAmendedPull struct {
	mu            sync.Mutex
	head, message string
	at            time.Time
}

func (p *coldAmendedPull) amend(head, message string) map[string]any {
	p.mu.Lock()
	p.head, p.message, p.at = head, message, p.at.Add(time.Minute)
	p.mu.Unlock()
	return p.answer()
}

func (p *coldAmendedPull) answer() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	pull := coldPull{repo: coldRepo, number: 61, head: p.head, at: p.at}.answer()
	pull["title"], pull["commits"] = "Tidy the build", 1
	pull["head"].(map[string]any)["ref"] = "tidy-the-build"
	return pull
}

func (p *coldAmendedPull) commits() []any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return []any{map[string]any{"sha": p.head, "commit": map[string]any{"message": p.message}}}
}

func (p *coldAmendedPull) serve(t *testing.T, rig *coldRig) string {
	t.Helper()
	target, err := url.Parse(rig.github.counter.URL())
	if err != nil {
		t.Fatalf("read the stand-in GitHub's address: %v", err)
	}
	path, through := fmt.Sprintf("/repos/%s/pulls/61", coldRepo), httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case path:
			coldAnswer(w, http.StatusOK, p.answer())
		case path + "/commits":
			coldAnswer(w, http.StatusOK, p.commits())
		default:
			through.ServeHTTP(w, r)
		}
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}

func TestBothRoutesUseTheCreditOfACorrectedCommitMessage(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	named := rig.issue(t, coldRepo, "Work the first commit message names by mistake", coldOpenChecks)
	corrected := rig.issue(t, coldRepo, "Work the corrected commit message names", coldOpenChecks)
	first, second := rig.github.stray(coldRepo), rig.github.stray(coldRepo)
	atFirst, atSecond := rig.recordKeyed(t, named, "k1", first), rig.recordKeyed(t, corrected, "k1", second)
	pull := &coldAmendedPull{at: coldMergedAt}
	intake := startColdIntake(t, rig, pull.serve(t, rig))

	intake.pullRequest(t, "opened", pull.amend(first, "Tidy the build\n\nDispatch: "+named))
	coldReadEach(t, rig, named, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k1", atFirst, first, "at_basis", "")
		coldPassStands(t, read, "k1", "yes", "")
	})

	amended := pull.amend(second, "Tidy the build\n\nDispatch: "+corrected)
	intake.pullRequest(t, "synchronize", amended)
	coldReadEach(t, rig, corrected, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k1", atSecond, second, "at_basis", "")
		coldPassStands(t, read, "k1", "yes", "")
	})
	coldReadEach(t, rig, named, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k1", atFirst, first, "other_commit", "")
		coldPassStands(t, read, "k1", "no", "")
	})
}

func TestBothRoutesKeepARunsTitleAppAndTimeAfterTheListenersRecordExpired(t *testing.T) {
	t.Parallel()
	const run, appID, title, app = int64(6100), int64(4242), "214 tests passed", "acme-ci"
	rig := newColdRig(t)
	issue := rig.issue(t, coldRepo, "Work merged more than a week ago", coldOpenChecks)
	pull := rig.github.merged(coldRepo, issue, 61)
	pull.at = time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -8)
	rig.store(t, pull)
	apitest.StoreCIChecksMap(t, rig.database, coldRepo, apitest.CiMapCommit, nil, map[string]int64{apitest.CiCheckRun: appID}, nil)
	completed := pull.at.Add(-time.Hour)
	rig.ci.W().Head(cieventstest.Run{Repo: coldRepo, SHA: pull.head, Name: apitest.CiCheckRun, ID: run, SuiteID: 6101,
		AppID: appID, AppSlug: app, Conclusion: "success", CompletedAt: completed, Title: title})
	cieventstest.ServeForTest(t, rig.database.Pool)
	expired := &apitest.ListenerBridgeFixture{Repository: coldRepo, Commit: pull.head}
	expired.Set(cistore.State{}, false, nil)
	for _, token := range coldTokens {
		for _, route := range coldRoutes {
			server := rig.server(t, func(options *testserver.TestServerOptions) { options.CiRecords, options.StagedCI = expired, true })
			read := rig.read(t, server, route.path(issue), token.token, fmt.Sprintf("the %s read of %s with %s", route.name, issue, token.name))
			coldNoSends(t, read)
			coldCIState(t, read, "c1", "pass")
			coldPassStands(t, read, "c1", "yes", "")
			c1, held := coldCheckOf(t, read, "c1")
			if !held {
				continue
			}
			if len(c1.Results) != 1 {
				t.Errorf("%s: c1 holds %+v, want the run's one result", read.what, c1.Results)
				continue
			}
			got := c1.Results[0]
			if got.ID != fmt.Sprintf("ci-run:%d", run) || !strings.Contains(got.Observed, title) || got.Actor.ID != app || !got.CreatedAt.Equal(completed) {
				t.Errorf("%s: c1's result is %s by %s at %s, observed %q; want ci-run:%d by %s at %s with the title %q",
					read.what, got.ID, got.Actor.ID, got.CreatedAt, got.Observed, run, app, completed, title)
			}
		}
	}
}
