package mergewindow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWindowTakeChecksReadTheirWorkflowStepsTogether(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	ctx := t.Context()
	db := storetest.Open(t)
	trace := storetest.NewStatementGate()
	records := mergebotstore.New(storetest.Traced(t, db.Pool, trace, nil))
	issues := []string{"ACME-1", "ACME-2", "ACME-3"}
	snapshot := window(pull(1, issueAt("ACME", 1)), pull(2, issueAt("ACME", 2)), pull(3, issueAt("ACME", 3)))
	snapshot.Bot = &mergewindow.BotFacts{}
	for i := range snapshot.PullRequests {
		pr := &snapshot.PullRequests[i]
		pr.Mergeable = mergewindow.MergeableYes
		pr.StoredHeadRef = pr.HeadRef
		pr.SuccessfulChecks = []string{"ci-ok"}
	}
	const step = "1aa10b0e-faa0-437f-96c3-57a2a5bf5f80"
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice');
			insert into issues (key, project_key, number, title, rank, created_by)
				select 'ACME-' || n, 'ACME', n, 'Issue ' || n, n::text, '{"kind":"system","id":"fixture"}'
				from generate_series(1, 3) n;
			insert into design_gate_publications (issue, published_at, open, open_present)
				values ('ACME-3', now(), false, true)`); err != nil {
			return err
		}
		now := time.Now()
		_, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
			ID: step, Issue: "ACME-3", Project: new("ACME"), Task: new("default"), Place: new(1),
			Kind: new(workflowstore.StepKindStep), Role: new("implementer"), Generation: new(int64(1)), StartedAt: &now,
			PullRequest: &workflowstore.StepPullRequest{Repo: snapshot.Repo, Number: 3},
		}, model.Actor{Kind: "session", ID: "legion-daemon:ACME", Proven: true}, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	bot := &mergebot.Bot{Modes: mergebot.Modes{snapshot.Repo: mergebot.ModeStage}, Stagings: records,
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return mergebot.IssueResults{Read: true}, nil
		}}
	e := &mergewindow.Evaluator{Bot: mergebot.View{Bot: bot, Store: records}}
	var reads [][]string
	trace.Arm(func(data pgx.TraceQueryStartData) bool {
		if strings.Contains(data.SQL, "n.made_at") && strings.Contains(data.SQL, "t.to_id = any($1)") {
			keys, _ := data.Args[0].([]string)
			reads = append(reads, slices.Clone(keys))
		}
		return false
	}, func(context.Context, *pgx.Conn) {})

	takes := mergewindow.BotTakesForTest(ctx, e, snapshot)
	for n := 1; n <= 3; n++ {
		take, found := takes[n]
		if !found || take.Take != (n != 3) || take.Unread != "" {
			t.Errorf("the take for #%d is %+v (found %t), want take=%t and readable", n, take, found, n != 3)
		}
	}
	if len(reads) != 1 || !slices.Equal(slices.Sorted(slices.Values(reads[0])), issues) {
		t.Fatalf("take checks read workflow steps for %v, want one read of %v", reads, issues)
	}

	tag, err := db.Pool.Exec(ctx, `update workflow_nodes set made_by = jsonb_set(made_by, '{id}', '[]')
		where kind = 'step' and id = $1`, step)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make #3's stored workflow actor unreadable: %d rows, %v", tag.RowsAffected(), err)
	}
	takes = mergewindow.BotTakesForTest(ctx, e, snapshot)
	if len(takes) != 3 || !takes[1].Take || !takes[2].Take || takes[3].Take || !takes[3].ResultsUnread {
		t.Fatalf("one malformed issue's workflow gave takes %+v, want #1 and #2 taken and only #3 unread", takes)
	}
}

// A pass sends each request to the conflict worker with its own deadline, the moment it stops
// waiting on the evaluator's clock, and keeps no error answer: the pull request whose question the
// worker answered with the deadline's error is Not judged, and the next pass asks that question
// again, and it alone.
func TestAPassSendsItsDeadlineAndAsksAgainWhatTheWorkerDidNotAnswer(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	heads := map[int]string{}
	var prs []mergewindow.PullRequest
	for n := 1; n <= 4; n++ {
		heads[n] = fmt.Sprintf("%040x", n)
		prs = append(prs, pull(n, issueAt("ACME", n), atHead(heads[n])))
	}
	s := window(prs...)
	s.Repo, s.BaseSHA = mergewindowtest.Repo, strings.Repeat("b", 40)
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	needed := mergewindow.Needed(s)
	late := needed[len(needed)-1]

	var mu sync.Mutex
	var asked []conflicts.Request
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		asked = append(asked, req)
		first := len(asked) == 1
		mu.Unlock()
		res := conflicts.Response{}
		for _, q := range req.Questions {
			a := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
			if first && q == late {
				a = deadlineError(q)
			}
			res.Answers = append(res.Answers, a)
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(worker.Close)
	h.Evaluator.Worker = conflicts.NewClient(worker.URL, worker.Client())

	before := h.Clock.Now()
	h.Pass()
	after := h.Clock.Now()
	mu.Lock()
	first := slices.Clone(asked)
	mu.Unlock()
	if len(first) != 1 || len(first[0].Questions) != len(needed) {
		t.Fatalf("the first pass sent %d requests, want one of its %d questions", len(first), len(needed))
	}
	if d := first[0].Deadline; d.Before(before.Add(5*time.Minute)) || d.After(after.Add(5*time.Minute)) {
		t.Fatalf("the request's deadline is %s, want the pass's, 5 minutes after it started between %s and %s", d, before, after)
	}
	if run, ok := h.GitHub.LatestCheckRun(late.Head); !ok || !strings.HasPrefix(run.Title, "Not judged:") {
		t.Fatalf("the pull request at %s, whose question has the deadline's error: %+v, want Not judged", late.Head, run)
	}

	h.Clock.Advance(time.Minute)
	h.Pass()
	mu.Lock()
	second := slices.Clone(asked[1:])
	mu.Unlock()
	if len(second) != 1 || !slices.Equal(second[0].Questions, []conflicts.Question{late}) {
		t.Fatalf("the next pass asked %+v, want the question the worker did not answer alone, %+v", second, late)
	}
	if run, ok := h.GitHub.LatestCheckRun(late.Head); !ok || strings.HasPrefix(run.Title, "Not judged:") {
		t.Fatalf("the pull request at %s once its question is answered: %+v, want judged", late.Head, run)
	}
}

// A pass sends no request the worker cannot work on: the worker answers a request that reaches it
// less than conflicts.DeadlineMargin before its deadline at once, with the deadline's error for
// every question, so such a request would only mark its questions sent and move the next pass's
// cursor past them unasked. The worker here answers the first request once the evaluator's clock
// is 3 s before the pass's deadline: the pass, with 14 requests' worth of questions, sends no
// request after the four already in flight.
func TestAPassSendsNoRequestTheWorkerCannotWorkOn(t *testing.T) {
	t.Parallel()
	t.Run("large_question_model", checkChurnQuestionCount)
	t.Run("pass_deadline", checkPassSendsNoRequestTheWorkerCannotWorkOn)
}

func checkPassSendsNoRequestTheWorkerCannotWorkOn(t *testing.T) {
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	var prs []mergewindow.PullRequest
	for n := 1; n <= 30; n++ {
		prs = append(prs, pull(n, issueAt("ACME", n), atHead(fmt.Sprintf("%040x", n))))
	}
	s := window(prs...)
	s.Repo, s.BaseSHA = mergewindowtest.Repo, strings.Repeat("b", 40)
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	if n := len(mergewindow.Needed(s)); n <= 5*64 {
		t.Fatalf("a pass asks %d questions, want more than five requests' worth", n)
	}
	var mu sync.Mutex
	requests, undated := 0, 0
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests++
		switch {
		case req.Deadline.IsZero():
			undated++
		case requests == 1:
			h.Clock.Advance(req.Deadline.Sub(h.Clock.Now()) - 3*time.Second)
		}
		mu.Unlock()
		res := conflicts.Response{}
		for _, q := range req.Questions {
			res.Answers = append(res.Answers, conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion})
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(worker.Close)
	h.Evaluator.Worker = conflicts.NewClient(worker.URL, worker.Client())
	h.Pass()
	mu.Lock()
	defer mu.Unlock()
	if undated > 0 {
		t.Fatalf("the pass sent %d of its %d requests with no deadline", undated, requests)
	}
	if requests == 0 || requests > 4 {
		t.Fatalf("the pass sent %d requests, want at most the four in flight when its clock passed the deadline less the margin", requests)
	}
}

func checkChurnQuestionCount(t *testing.T) {
	const (
		open     = 1026
		inFlight = 2
		holders  = 14
		top      = open - inFlight
	)
	bot := &mergewindow.BotFacts{Takes: make(map[int]mergewindow.BotTake, holders)}
	prs := make([]mergewindow.PullRequest, 0, open)
	for n := 1; n <= open; n++ {
		head := fmt.Sprintf("%040x", n)
		switch {
		case n > top:
			prs = append(prs, pull(n, issueAt("ACME", open-n+1), atHead(head)))
			bot.InFlight = append(bot.InFlight, mergewindow.HeadRef{Number: n, Head: head})
		case n > top-holders:
			prs = append(prs, pull(n, issueAt("ACME", open-n+1), atHead(head)))
			bot.Takes[n] = mergewindow.BotTake{Take: true}
		default:
			prs = append(prs, pull(n, issueAt("ACME", 100+n), atHead(head), changesRequested))
		}
	}
	s := window(prs...)
	s.Repo, s.BaseSHA, s.Bot = mergewindowtest.Repo, strings.Repeat("b", 40), bot
	// Everyone asks about each other in-flight head. Lower-ranked subjects ask about all the
	// ranked holders, and each pair of ranked holders contributes one more question.
	const want = inFlight*(open-1) + (top-holders)*holders + holders*(holders-1)/2
	if n := len(mergewindow.Needed(s)); n != want {
		t.Fatalf("a pass for %d open pull requests asks %d questions, want %d", open, n, want)
	}
}

// Each pass must finish without advancing the evaluator to its deadline, even when the origin
// holds its lazy fetch. The next base is installed while older conflict work is paused, after
// the origin has held that fetch. Pass seven also installs an intermediate base before the hold.
// Gaps between passes are on the evaluator's clock; only the test watchdog can end a stuck pass.
func TestTheWindowKeepsAdmittingWhileTheBaseMovesAndFetchesStall(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	const (
		open         = 17
		wide         = 24
		fullStalls   = 4
		wavePass     = 6
		beforeStall  = 7
		firstWave    = 4
		top          = open - 2
		rival        = top - 1
		firstMember  = open - 1
		secondMember = open
		firstHeld    = 4
		secondHeld   = 3
		batchSize    = 64
	)
	gaps := [...]time.Duration{6, 6, 7, 9, 10, 12, 9, 14}
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	o := h.Origin
	churn := func(line int, edit string) string {
		var b strings.Builder
		for i := 1; i <= 200; i++ {
			if i == line {
				fmt.Fprintln(&b, edit)
			} else {
				fmt.Fprintf(&b, "churn %d\n", i)
			}
		}
		return b.String()
	}
	commits := []mergewindowtest.ImportedCommit{{Parent: o.SHA("main"), Message: "churn", Files: map[string]string{"churn.txt": churn(0, "")}}}
	for k := 1; k <= len(gaps)+1; k++ {
		if k == beforeStall+1 {
			commits = append(commits, mergewindowtest.ImportedCommit{Parent: fmt.Sprintf("#%d", len(commits)-1),
				Message: "base before the lazy fetch stalls", Files: map[string]string{"intermediate.txt": "an independent base\n"}})
		}
		message := fmt.Sprintf("base %d", k)
		commits = append(commits, mergewindowtest.ImportedCommit{Parent: fmt.Sprintf("#%d", len(commits)-1), Message: message,
			Files: map[string]string{"churn.txt": churn(k, message)}})
	}
	firstHead := len(commits)
	for n := 1; n <= wide; n++ {
		content := fmt.Sprintln(n)
		files := map[string]string{fmt.Sprintf("f/%d.txt", n): content}
		switch n {
		case firstMember:
			files["churn.txt"] = churn(160, "first in flight")
			files["first-member.txt"] = content
		case secondMember:
			files["churn.txt"] = churn(170, "second in flight")
			files["second-member.txt"] = content
		case firstHeld:
			files["first-member.txt"] = content
		case secondHeld:
			files["second-member.txt"] = content
		case top, rival:
			files["ranked.txt"] = content
		case 1, 2:
			files["mover.txt"] = content
		}
		commits = append(commits, mergewindowtest.ImportedCommit{Parent: "#0", Message: fmt.Sprintf("head %d", n), Files: files})
	}
	work := h.Work()
	shas := o.Import(t, work, commits...)
	o.Push(t, work, shas[1:]...)
	bases, heads := shas[1:firstHead], shas[firstHead:]
	earlyBase := bases[beforeStall]
	bases = slices.Delete(bases, beforeStall, beforeStall+1)
	origin := o.ServeStalling(t)
	blobRefs := make([]string, len(bases))
	for k, base := range bases {
		blobRefs[k] = base + ":churn.txt"
	}
	blobs := strings.Fields(o.Git(t, work, append([]string{"rev-parse"}, blobRefs...)...))
	if len(blobs) != len(bases) {
		t.Fatalf("found %d churn.txt blobs for %d bases", len(blobs), len(bases))
	}
	holding := make([]<-chan struct{}, len(bases))
	releaseFetch := make([]chan struct{}, len(bases))
	for k, blob := range blobs {
		if k >= fullStalls {
			releaseFetch[k] = make(chan struct{})
		}
		holding[k] = origin.HoldOnce(blob, releaseFetch[k])
	}

	worker := conflicts.NewHandler(t.TempDir(), origin.URL, 16)
	if err := conflicts.SetStallBound(worker, time.Second); err != nil {
		t.Fatal(err)
	}
	testEnd := t.Context()
	var mu sync.Mutex
	var pausing *pausedWork
	if err := conflicts.PauseConflictWork(worker, func(req conflicts.Request) {
		mu.Lock()
		p := pausing
		if p == nil || req.Base != p.base {
			mu.Unlock()
			return
		}
		var startFetch <-chan struct{}
		select {
		case <-p.paused:
			startFetch = p.startFetch
		default:
			close(p.paused)
			if p.startFetch == nil {
				pausing = nil
			}
		}
		mu.Unlock()
		select {
		case <-startFetch:
		case <-p.release:
		case <-testEnd.Done():
		}
	}); err != nil {
		t.Fatal(err)
	}
	type exchange struct {
		questions []conflicts.Question
		answers   []conflicts.Answer
	}
	requests := make(map[string][]exchange, len(bases))
	waveBase := bases[wavePass-1]
	waveArrivals := 0
	var waveReplied bool
	firstWaveArrived := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/conflicts" {
			worker.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var req conflicts.Request
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		wave, full := req.Base == waveBase, len(req.Questions) == batchSize
		if wave && full {
			mu.Lock()
			waveArrivals++
			if waveArrivals == firstWave {
				close(firstWaveArrived)
			}
			mu.Unlock()
			select {
			case <-firstWaveArrived:
			case <-r.Context().Done():
				return
			}
		} else if wave {
			mu.Lock()
			second := waveArrivals == firstWave && waveReplied
			mu.Unlock()
			if !second {
				t.Errorf("pass %d received its short request before any of its four full requests replied", wavePass)
				http.Error(w, "the short request reached the first wave", http.StatusConflict)
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		rec := httptest.NewRecorder()
		worker.ServeHTTP(rec, r)
		var res conflicts.Response
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
				t.Errorf("read the worker's response at base %s: %v", req.Base, err)
			}
		}
		mu.Lock()
		if wave && full && len(res.Answers) == batchSize {
			waveReplied = true
		}
		requests[req.Base] = append(requests[req.Base], exchange{req.Questions, res.Answers})
		mu.Unlock()
		maps.Copy(w.Header(), rec.Header())
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())

	bot := &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{}}
	var prs []mergewindow.PullRequest
	for n := 1; n <= wide; n++ {
		head := atHead(heads[n-1])
		switch {
		case n == firstMember || n == secondMember:
			prs = append(prs, pull(n, issueAt("ACME", wide-n+1), head))
			bot.InFlight = append(bot.InFlight, mergewindow.HeadRef{Number: n, Head: heads[n-1]})
		case n > 1:
			prs = append(prs, pull(n, issueAt("ACME", wide-n+1), head))
			bot.Takes[n] = mergewindow.BotTake{Take: true}
		default:
			prs = append(prs, pull(n, issueAt("ACME", 100+n), head, changesRequested))
		}
	}
	var base string
	var active []mergewindow.PullRequest
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) {
		s := window(active...)
		s.Repo, s.BaseSHA, s.Bot = mergewindowtest.Repo, base, bot
		return s, nil
	}
	var evaluation mergewindow.Evaluation
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, _ mergewindow.Snapshot, e mergewindow.Evaluation) {
		evaluation = e
	}
	moverServer := httptest.NewServer(worker)
	t.Cleanup(moverServer.Close)
	mover := conflicts.NewClient(moverServer.URL, moverServer.Client())
	giveUp := testwait.Context(t)
	bothBefore := func(a, b, end <-chan struct{}) bool {
		for a != nil || b != nil {
			select {
			case <-a:
				a = nil
			case <-b:
				b = nil
			case <-end:
				return false
			case <-giveUp.Done():
				return false
			}
		}
		return true
	}
	installed := 0
	move := func(base string, at int) {
		t.Helper()
		q := conflicts.Question{Head: heads[1], Protected: heads[0]}
		res, err := mover.Conflicts(giveUp, conflicts.Request{Repo: mergewindowtest.Repo, Base: base, Questions: []conflicts.Question{q}})
		if err != nil {
			t.Fatalf("the mover's comparison at base %d: %v", at, err)
		}
		stats, _ := conflicts.Stats(worker, mergewindowtest.Repo)
		if moves := stats.BaseMoves; len(moves) != installed+1 || moves[installed].Error != "" {
			t.Fatalf("after the request at base %d the worker records the base moves %+v, want %d, the last with no error", at, moves, installed+1)
		}
		installed++
		if a := res.Answers[0]; a.Question != q || a.Verdict != conflicts.VerdictConflict || !slices.Equal(a.Files, []string{"mover.txt"}) {
			t.Fatalf("the mover compared #%d with #%d at base %d: %+v, want a conflict in mover.txt", 2, 1, at, a)
		}
	}
	move(bases[0], 1)

	var previouslyMissing []int
	var previousLateJudged bool
	for k, at := range bases {
		pass := k + 1
		base, evaluation = at, mergewindow.Evaluation{}
		active = prs[:open]
		if pass == wavePass {
			active = prs
		}
		var p *pausedWork
		if pass < len(bases) {
			p = &pausedWork{base: at, paused: make(chan struct{}), release: make(chan struct{})}
			if pass == beforeStall {
				p.startFetch = make(chan struct{})
			}
			mu.Lock()
			pausing = p
			mu.Unlock()
		}
		heldBefore := origin.Held()
		started := time.Now()
		done := make(chan struct{})
		hold := holding[k]
		select {
		case <-hold:
			t.Fatalf("the lazy fetch at base %d was held before its evaluator pass", pass)
		default:
		}
		go func() {
			defer close(done)
			h.Pass()
		}()
		releaseHeldFetch := func() {
			if release := releaseFetch[k]; release != nil {
				close(release)
			}
		}
		if p != nil {
			func() {
				defer close(p.release)
				if p.startFetch != nil {
					if !bothBefore(p.paused, nil, done) {
						if giveUp.Err() == nil {
							t.Fatalf("pass %d ended before its conflict work paused", pass)
						}
						return
					}
					select {
					case <-hold:
						t.Fatalf("pass %d held its lazy fetch before the independent comparison at base %d", pass, pass+1)
					default:
					}
					t.Logf("pass %d: starting the independent comparison at base %d before its lazy fetch stalls (intermediate %s)", pass, pass+1, earlyBase)
					move(earlyBase, pass+1)
					select {
					case <-hold:
						t.Fatalf("pass %d held its lazy fetch before the independent comparison at base %d finished", pass, pass+1)
					default:
					}
					t.Logf("pass %d: independent comparison finished before its lazy fetch stalled", pass)
					// Keep the first request paused for the second move; another can now fetch.
					close(p.startFetch)
				}
				if !bothBefore(hold, p.paused, done) {
					if giveUp.Err() == nil {
						t.Fatalf("pass %d ended before the origin held its lazy fetch while its conflict work was paused", pass)
					}
					return
				}
				releaseHeldFetch()
				move(bases[k+1], pass+1)
				select {
				case <-done:
					t.Fatalf("pass %d ended without waiting for its paused conflict work", pass)
				default:
				}
				t.Logf("pass %d: independent comparison installed base %d (%s) while the earlier request was paused", pass, pass+1, bases[k+1])
			}()
		} else if bothBefore(hold, nil, done) {
			releaseHeldFetch()
		} else if giveUp.Err() == nil {
			t.Fatalf("pass %d ended before its lazy fetch was held", pass)
		}
		timedOut := waitForChurnPass(giveUp, done, func() { h.Clock.Advance(5 * time.Minute) })
		held := origin.Held() - heldBefore
		took := time.Since(started)
		mu.Lock()
		pausing = nil
		exchanges := requests[base]
		mu.Unlock()
		asked := map[conflicts.Question]bool{}
		answered, fullServed := 0, 0
		late := map[string]bool{}
		for _, exchange := range exchanges {
			served := false
			for i, q := range exchange.questions {
				asked[q] = true
				if i >= len(exchange.answers) {
					continue
				}
				a := exchange.answers[i]
				if a.Question != q || a.Method != conflicts.MethodVersion ||
					(a.Verdict != conflicts.VerdictClean && a.Verdict != conflicts.VerdictConflict && a.Verdict != conflicts.VerdictChangeConflictsBase) {
					continue
				}
				answered++
				served = true
				if len(exchange.questions) < batchSize {
					late[q.Head] = true
				}
			}
			if served && len(exchange.questions) == batchSize {
				fullServed++
			}
		}
		var admitted []int
		for _, a := range evaluation.Admissions {
			if a.Kind == mergewindow.Free {
				admitted = append(admitted, a.Number)
			}
		}
		verdicts := make(map[int]mergewindow.PullRequestVerdict, len(active))
		lateJudged := false
		for _, v := range evaluation.Heads {
			for _, p := range v.PullRequests {
				verdicts[p.Number] = p
				lateJudged = lateJudged || late[v.Head] && p.Kind != mergewindow.NotJudged
			}
		}
		var missing []int
		for n := 1; n <= len(active); n++ {
			if v, ok := verdicts[n]; !ok || v.Kind == mergewindow.NotJudged {
				missing = append(missing, n)
			}
		}
		if answered == 0 || !slices.Contains(admitted, top) {
			t.Fatalf("pass %d answered %d questions and admitted %d pull requests %v while the origin held %d of its fetches (ended at its deadline: %t, after %v), want answers and the top-ranked ready #%d among those admitted",
				pass, answered, len(admitted), admitted, held, timedOut, took, top)
		}
		if timedOut {
			t.Fatalf("pass %d reached the test's watchdog deadline before its completion was checked", pass)
		}
		for _, want := range []struct {
			subject, holder int
			file            string
		}{{rival, top, "ranked.txt"}, {firstHeld, firstMember, "first-member.txt"}, {secondHeld, secondMember, "second-member.txt"}} {
			v := verdicts[want.subject]
			if v.Kind != mergewindow.Held || !slices.ContainsFunc(v.Holders, func(h mergewindow.Holder) bool {
				return h.Number == want.holder && slices.Contains(h.Files, want.file)
			}) || slices.Contains(admitted, want.subject) {
				t.Fatalf("pass %d: #%d has verdict %v with holders %v and free admissions %v, want it held by #%d on %s",
					pass, want.subject, v.Kind, v.Holders, admitted, want.holder, want.file)
			}
		}
		select {
		case <-hold:
		default:
			t.Fatalf("pass %d: the origin never held the lazy fetch of its base's churn.txt", pass)
		}
		if held != 1 {
			t.Fatalf("pass %d: the origin held %d lazy fetches, want one", pass, held)
		}
		if pass == wavePass {
			if fullServed != firstWave || len(exchanges) != firstWave+1 || !lateJudged {
				t.Fatalf("pass %d did not judge a subject from the second request wave: %d full replies, %d requests, judged a subject from the final request: %t",
					pass, fullServed, len(exchanges), lateJudged)
			}
			t.Logf("pass %d: judged a subject in the second request wave after %d full worker requests", pass, firstWave)
		}
		if len(asked) <= 2*batchSize || fullServed < 2 || len(late) == 0 {
			t.Fatalf("pass %d at base %s: asked %d distinct questions in %d requests, served %d full requests and answered for %d subjects in the remaining request; want more than 128 questions and answers in all three requests",
				pass, base, len(asked), len(exchanges), fullServed, len(late))
		}
		t.Logf("pass %d: took %v, asked %d questions, answered %d in %d requests, admitted %d pull requests, held %d origin fetch, left %d subjects not judged, judged a subject from beyond the first two requests: %t",
			pass, took, len(asked), answered, len(exchanges), len(admitted), held, len(missing), lateJudged)
		if pass > 1 && !previousLateJudged && !lateJudged {
			t.Fatalf("no subject answered by the worker beyond the first two requests was judged in either pass %d or %d", pass-1, pass)
		}
		previousLateJudged = lateJudged
		for _, n := range previouslyMissing {
			if slices.Contains(missing, n) {
				t.Fatalf("#%d was judged in neither pass %d nor pass %d", n, pass-1, pass)
			}
		}
		previouslyMissing = missing
		if pass < len(bases) {
			h.Clock.Advance(gaps[k] * time.Second)
		}
	}
	if installed != len(bases)+1 {
		t.Fatalf("the worker installed %d bases, want %d including the intermediate base before the hold", installed, len(bases)+1)
	}
}

// A request at an older base can reach the worker after a newer base is installed. It is answered
// at its own base, where #4 merges, and leaves the newer base, which #4 conflicts with, installed.
func TestARequestAtTheOlderBaseThatArrivesLateIsAnsweredAndMovesNoBase(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	older := h.Commit(h.Origin.SHA("main"), "older base", map[string]string{"base.txt": "older\n"})
	newer := h.Commit(older, "newer base", map[string]string{"base.txt": "newer\n"})
	var heads []string
	var prs []mergewindow.PullRequest
	for i, files := range []map[string]string{{"s.txt": "1\n"}, {"s.txt": "2\n"}, {"t.txt": "3\n"}, {"base.txt": "4\n"}} {
		n := i + 1
		heads = append(heads, h.Commit(older, fmt.Sprintf("head %d", n), files))
		prs = append(prs, pull(n, issueAt("ACME", n), atHead(heads[i])))
	}
	s := window(prs...)
	s.Repo, s.BaseSHA = mergewindowtest.Repo, older
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }

	worker := conflicts.NewHandler(t.TempDir(), h.Origin.URL(), 4)
	arrived, letGo := make(chan struct{}, 8), make(chan struct{})
	replies := make(chan []byte, 8)
	held := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/conflicts" {
			worker.ServeHTTP(w, r)
			return
		}
		arrived <- struct{}{}
		select {
		case <-letGo:
		case <-r.Context().Done():
			return
		}
		rec := httptest.NewRecorder()
		worker.ServeHTTP(rec, r)
		replies <- rec.Body.Bytes()
		maps.Copy(w.Header(), rec.Header())
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(held.Close)
	release := sync.OnceFunc(func() { close(letGo) })
	t.Cleanup(release)
	h.Evaluator.Worker = conflicts.NewClient(held.URL, held.Client())
	direct := httptest.NewServer(worker)
	t.Cleanup(direct.Close)
	mover := conflicts.NewClient(direct.URL, direct.Client())
	requireMoves := func(want int, after string) {
		t.Helper()
		stats, _ := conflicts.Stats(worker, mergewindowtest.Repo)
		if len(stats.BaseMoves) != want || slices.ContainsFunc(stats.BaseMoves, func(m conflicts.BaseMove) bool { return m.Error != "" }) {
			t.Fatalf("%s the worker records the base moves %+v, want %d with no error", after, stats.BaseMoves, want)
		}
	}
	move := func(base string) {
		t.Helper()
		q := conflicts.Question{Head: heads[1], Protected: heads[0]}
		if _, err := mover.Conflicts(testwait.Context(t), conflicts.Request{Repo: mergewindowtest.Repo, Base: base, Questions: []conflicts.Question{q}}); err != nil {
			t.Fatalf("the mover's comparison at base %s: %v", base, err)
		}
	}

	move(older)
	requireMoves(1, "after a request at the older base")
	done := make(chan struct{})
	go func() { defer close(done); h.Pass() }()
	testwait.Receive(t, "the pass's request at the older base", arrived)
	move(newer)
	requireMoves(2, "after a request at the newer base")
	release()
	testwait.Receive(t, "the pass to end", done)

	if len(replies) != 1 {
		t.Fatalf("the pass sent %d requests, want one", len(replies))
	}
	var response conflicts.Response
	if reply := <-replies; json.Unmarshal(reply, &response) != nil {
		t.Fatalf("read the worker's reply to the late request: %s", reply)
	}
	got := map[conflicts.Question]string{}
	for _, a := range response.Answers {
		got[a.Question] = fmt.Sprint(a.Verdict, a.Files)
	}
	want := map[conflicts.Question]string{}
	for _, q := range mergewindow.Needed(s) {
		want[q] = fmt.Sprint(conflicts.VerdictClean, []string{})
		if q.Head == heads[1] && q.Protected == heads[0] {
			want[q] = fmt.Sprint(conflicts.VerdictConflict, []string{"s.txt"})
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("the worker answered the late request %v, want %v", got, want)
	}
	requireMoves(2, "after the late request at the older base")
}

func waitForChurnPass(watchdog context.Context, done <-chan struct{}, advanceClock func()) bool {
	select {
	case <-done:
		return watchdog.Err() != nil
	case <-watchdog.Done():
		advanceClock()
		<-done
		return true
	}
}

type pausedWork struct {
	base       string
	startFetch chan struct{} // if set, later requests wait here before starting the held fetch
	paused     chan struct{}
	release    chan struct{}
}
