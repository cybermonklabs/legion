package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	historyStaleEvery    = 5 * time.Second
	historyMovedEvery    = 10 * time.Second
	historyWithheldEvery = 30 * time.Second
	historyStaleKnown    = 3
	historyStoredEvery   = time.Second
	historyStoredLongest = 120 * time.Second
)

var errHistoryNoTips = errors.New("the database holds no branch_tips table")

type historyTips func(ctx context.Context, repo, branch string) (string, error)

func historyTipsOf(pool *pgxpool.Pool) historyTips {
	return func(ctx context.Context, repo, branch string) (string, error) {
		var tip string
		err := pool.QueryRow(ctx, `select tip from branch_tips where repo = lower($1) and branch = $2`, repo, branch).Scan(&tip)
		var pgErr *pgconn.PgError
		switch {
		case errors.As(err, &pgErr) && pgErr.Code == "42P01":
			return "", errHistoryNoTips
		case errors.Is(err, pgx.ErrNoRows):
			return "", nil
		}
		return tip, err
	}
}

type historyWindow struct {
	plan          resultsHistoryPlan
	idx           *historyIndex
	fake          historyFakeClient
	dispatch      *historyDispatch
	poster        webhookPoster
	tips          historyTips
	duration      time.Duration
	completeRate  float64
	staleEvery    time.Duration
	movedEvery    time.Duration
	withheldEvery time.Duration
	storedEvery   time.Duration
	storedLongest time.Duration
	now           func() time.Time
	sleep         func(context.Context, time.Time) bool
	lg            *log.Logger

	ids    atomic.Int64
	mu     sync.Mutex
	rec    historyWindowRecord
	stored map[string]chan struct{}
	probe  sync.WaitGroup
	writes sync.WaitGroup
}

func (w *historyWindow) read(ctx context.Context, class, route, key string) historyRead {
	r, ok := w.fetch(ctx, class, route, key)
	if ok {
		w.keep(r)
	}
	return r
}

func (w *historyWindow) fetch(ctx context.Context, class, route, key string) (historyRead, bool) {
	id := w.ids.Add(1)
	r := historyRead{ID: id, Class: class, Route: route, Issue: key, At: w.now().UTC()}
	started := time.Now()
	status, _, body, err := w.dispatch.do(ctx, http.MethodGet, historyRoutePath(route, key), historyUserAgent(class, id), nil)
	r.ElapsedMS = float64(time.Since(started).Microseconds()) / 1000
	r.Status = status
	if err == nil && status == http.StatusOK {
		if answer, perr := projectResultsAnswer(body); perr == nil {
			answer.Status = status
			r.NotKnown, r.Reasons = notKnownOf(answer)
			r.Answer = &answer
		} else {
			r.Reasons = []string{"answer: " + perr.Error()}
		}
	}
	return r, ctx.Err() == nil || err == nil
}

func (w *historyWindow) keep(r historyRead) {
	w.mu.Lock()
	w.rec.Reads = append(w.rec.Reads, r)
	w.mu.Unlock()
}

func (w *historyWindow) ruleCounts(ctx context.Context) (map[string]githubfake.RuleCounts, error) {
	var counts struct {
		Rules map[string]githubfake.RuleCounts `json:"rules"`
	}
	err := w.fake.get(ctx, githubfake.CountsPath, &counts)
	return counts.Rules, err
}

func (w *historyWindow) withheldRead(ctx context.Context, route, key string, rules []string) historyRead {
	before, berr := w.ruleCounts(ctx)
	r, ok := w.fetch(ctx, historyReadWithheld, route, key)
	after, aerr := w.ruleCounts(ctx)
	if err := errors.Join(berr, aerr); err != nil {
		w.lg.Printf("read the fake's watches around withheld read %d of %s: %v", r.ID, key, err)
	} else {
		r.Rules = make(map[string]int, len(rules))
		for _, id := range rules {
			was, held := before[id]
			now, holds := after[id]
			if held && holds {
				r.Rules[id] = now.Matched - was.Matched
			}
		}
	}
	if ok {
		w.keep(r)
	}
	return r
}

func (w *historyWindow) readBoth(ctx context.Context, class, key string) bool {
	known := true
	for _, route := range []string{historyRouteV1, historyRouteV2} {
		r := w.read(ctx, class, route, key)
		known = known && r.Status == http.StatusOK && r.Answer != nil && r.NotKnown == 0
	}
	return known
}

func (w *historyWindow) every(ctx context.Context, interval time.Duration, tick func() bool) {
	w.probe.Go(func() {
		next := w.now()
		for ctx.Err() == nil {
			if !tick() {
				return
			}
			next = next.Add(interval)
			if !w.sleep(ctx, next) {
				return
			}
		}
	})
}

func (w *historyWindow) startProbes(ctx context.Context) {
	var complete, withheld []string
	watches := map[string][]string{}
	for _, issue := range w.plan.Issues {
		if issue.Complete {
			complete = append(complete, issue.Key)
		}
		if issue.Withheld {
			withheld = append(withheld, issue.Key)
			for _, number := range issue.Pulls {
				watches[issue.Key] = append(watches[issue.Key], historyWatchesOf(issue.Repo, number)...)
			}
		}
	}
	if len(complete) > 0 && w.completeRate > 0 {
		n := 0
		w.every(ctx, time.Duration(float64(time.Second)/w.completeRate), func() bool {
			route := historyRouteV1
			if n%2 == 1 {
				route = historyRouteV2
			}
			w.read(ctx, historyReadComplete, route, complete[(n/2)%len(complete)])
			n++
			return true
		})
	}
	if len(withheld) > 0 {
		w.every(ctx, w.withheldEvery, func() bool {
			for _, key := range withheld {
				for _, route := range []string{historyRouteV1, historyRouteV2} {
					w.withheldRead(ctx, route, key, watches[key])
				}
			}
			return true
		})
	}
}

func (w *historyWindow) stale(ctx context.Context, keys []string) {
	for _, key := range keys {
		known := 0
		w.every(ctx, w.staleEvery, func() bool {
			if w.readBoth(ctx, historyReadStale, key) {
				known++
			} else {
				known = 0
			}
			return known < historyStaleKnown
		})
	}
}

func (w *historyWindow) moved(ctx context.Context, keys []string) {
	for _, key := range keys {
		w.every(ctx, w.movedEvery, func() bool {
			w.readBoth(ctx, historyReadMoved, key)
			return true
		})
	}
}

func (w *historyWindow) storedSignal(tip string) chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stored == nil {
		w.stored = map[string]chan struct{}{}
	}
	signal := w.stored[tip]
	if signal == nil {
		signal = make(chan struct{})
		w.stored[tip] = signal
	}
	return signal
}

func (w *historyWindow) storedAt(ctx context.Context, index int, move githubfake.Move) {
	if w.tips == nil {
		return
	}
	signal := w.storedSignal(move.Tip)
	w.probe.Go(func() {
		deadline := w.now().Add(w.storedLongest)
		for {
			tip, err := w.tips(ctx, move.Repository, move.Branch)
			if errors.Is(err, errHistoryNoTips) {
				return
			}
			if err == nil && tip == move.Tip {
				w.mu.Lock()
				w.rec.Steps[index].StoredAt = w.now().UTC()
				w.mu.Unlock()
				close(signal)
				return
			}
			next := w.now().Add(w.storedEvery)
			if next.After(deadline) || !w.sleep(ctx, next) {
				return
			}
		}
	})
}

func (w *historyWindow) staleAfter(ctx context.Context, tip string, keys []string) {
	signal := w.storedSignal(tip)
	w.probe.Go(func() {
		select {
		case <-signal:
			w.stale(ctx, keys)
		case <-ctx.Done():
		}
	})
}

func (w *historyWindow) step(ctx, probes context.Context, s historyStep, n int) {
	at := w.now().UTC()
	run := historyStepRun{Kind: s.Kind, Planned: time.Duration(s.At * float64(w.duration)), At: at, Deliveries: map[string]int{}}
	var errs []string
	if s.Rule != nil {
		if err := w.fake.post(ctx, githubfake.RulesPath, *s.Rule); err != nil {
			errs = append(errs, err.Error())
		}
	}
	refused := false
	if s.Move != nil {
		move := *s.Move
		if move.Merge != nil {
			merge := *move.Merge
			merge.At = at.Truncate(time.Second)
			move.Merge = &merge
		}
		run.Repo, run.Branch, run.Tip = move.Repository, move.Branch, move.Tip
		if err := w.fake.post(ctx, githubfake.MovesPath, move); err != nil {
			errs = append(errs, err.Error()+"; its events are not posted, since the fake does not hold the move")
			refused = true
		} else {
			run.Told = true
		}
	}
	for i, e := range s.Events {
		if refused {
			break
		}
		if e.Merged && e.At.IsZero() {
			e.At = at.Truncate(time.Second)
		}
		d, err := historyEventDelivery(w.idx, e, "window", n*100+i, w.now().UTC())
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		answer := w.poster.postBody(ctx, d.event, d.guid, d.body)
		run.Deliveries[e.Kind+" "+answer]++
		if e.Kind == "push" && run.PushedAt.IsZero() {
			run.PushedAt = w.now().UTC()
		}
	}
	if s.Result != nil {
		result := *s.Result
		w.writes.Go(func() {
			if result.Refuse != nil {
				if err := w.fake.post(ctx, githubfake.RulesPath, *result.Refuse); err != nil {
					w.lg.Printf("arm the rule of the refused write on %s: %v", result.Issue, err)
				}
			}
			write := w.dispatch.writeResult(ctx, result, w.plan.Checks, w.now, w.sleep)
			w.mu.Lock()
			w.rec.Results = append(w.rec.Results, write)
			w.mu.Unlock()
		})
	}
	run.Error = strings.Join(errs, "; ")
	w.mu.Lock()
	index := len(w.rec.Steps)
	w.rec.Steps = append(w.rec.Steps, run)
	w.mu.Unlock()
	if run.Told {
		w.storedAt(probes, index, *s.Move)
	}
	switch {
	case s.Kind == historyStepStaleOpen:
		w.staleAfter(probes, s.After, s.Issues)
	case s.Move != nil && len(s.Issues) > 0:
		w.moved(probes, s.Issues)
	}
	if run.Error != "" {
		w.lg.Printf("step %d (%s at %s): %s", n, s.Kind, run.Planned, run.Error)
	}
}

func (w *historyWindow) run(ctx context.Context, start time.Time) historyWindowRecord {
	w.rec = historyWindowRecord{Schema: resultsHistorySchema, Started: start.UTC(), Steps: []historyStepRun{}, Results: []historyWrite{}, Reads: []historyRead{}}
	end := start.Add(w.duration)
	probes, stop := context.WithDeadline(ctx, end)
	defer stop()
	w.startProbes(probes)
	for n, s := range w.plan.Window {
		if !w.sleep(ctx, start.Add(time.Duration(s.At*float64(w.duration)))) {
			break
		}
		w.step(ctx, probes, s, n)
	}
	w.sleep(ctx, end)
	stop()
	w.probe.Wait()
	w.writes.Wait()
	var counts struct {
		Rules map[string]githubfake.RuleCounts `json:"rules"`
	}
	if err := w.fake.get(ctx, githubfake.CountsPath, &counts); err != nil {
		w.lg.Printf("read the fake's counts: %v", err)
	}
	w.rec.Rules = counts.Rules
	if err := w.fake.get(ctx, githubfake.MovesPath, &w.rec.Moves); err != nil {
		w.lg.Printf("read the fake's moves: %v", err)
	}
	w.rec.Ended = w.now().UTC()
	return w.rec
}

func runResultsHistoryWindow(args []string) error {
	fs := newCommandFlagSet("results-history-window", "-plan <plan> -fake <url> -listener <url> -secret-file <path> -url <dispatch> -token-file <path> -duration <d> [-warmup 30s] [-complete-rate 1] [-pg-file <path>] -out <record>",
		"Runs the window of loadgen results-history-plan's plan after -warmup: each step at its offset (the rule armed and the fake told\n"+
			"the move before its events are posted in order, or a result written, retried after a refusal's Retry-After), and reads of the\n"+
			"results routes, each naming its class and id in its User-Agent: the complete issues at -complete-rate; the stale issues every 5 s,\n"+
			"each until three reads in a row are known, from when branch_tips names the tip of the push they follow, so never without\n"+
			"-pg-file; the moved issues every 10 s from their move; and the withheld issues every 30 s, one read at a time, each with the\n"+
			"matches of its issue's watches the fake counted while it was in flight. With -pg-file it polls branch_tips each second after a\n"+
			"move until it names the move's tip. At the end it reads the fake's rule counts and moves, and writes the record.")
	planPath := fs.String("plan", "", "loadgen results-history-plan's plan (required)")
	fakeURL := fs.String("fake", "", "the GitHub fake's base URL (required)")
	listener := fs.String("listener", "", "the listener's GitHub route, http://<listener>/webhook/github (required)")
	secretFile := fs.String("secret-file", "", "file holding the listener's GitHub webhook secret (required)")
	dispatchURL := fs.String("url", "", "Dispatch's base URL (required)")
	tokenFile := fs.String("token-file", "", "file holding a Dispatch token that reads and writes results (required)")
	pgFile := fs.String("pg-file", "", "file holding the copy's Postgres URL, read for when Dispatch stored each move's tip")
	warmup := fs.Duration("warmup", 30*time.Second, "how long after the start the window opens")
	duration := fs.Duration("duration", 0, "the window's duration, of which each step's offset is a fraction (required)")
	completeRate := fs.Float64("complete-rate", 1, "reads of the complete issues a second, both routes in turn")
	out := fs.String("out", "", "where the record is written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *planPath == "" || *fakeURL == "" || *listener == "" || *secretFile == "" || *dispatchURL == "" || *tokenFile == "" || *out == "":
		return errors.New("-plan, -fake, -listener, -secret-file, -url, -token-file and -out are required")
	case *duration <= 0:
		return errors.New("-duration is required: the window's duration")
	case *warmup < 0:
		return fmt.Errorf("-warmup must be at least 0, not %s", *warmup)
	case *completeRate < 0 || *completeRate != *completeRate:
		return fmt.Errorf("-complete-rate must be at least 0, not %g", *completeRate)
	}
	var token, secret, pg string
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}, credentialFile{"-secret", "-secret-file", *secretFile, &secret},
		credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return err
	}
	plan, err := readResultsHistoryPlan(*planPath)
	if err != nil {
		return fmt.Errorf("-plan: %w", err)
	}
	ctx := context.Background()
	w := &historyWindow{plan: plan, idx: newHistoryIndex(plan.History), fake: newHistoryFakeClient(*fakeURL), dispatch: newHistoryDispatch(*dispatchURL, token),
		poster:   webhookPoster{client: &http.Client{Timeout: 30 * time.Second}, listener: *listener, secret: secret},
		duration: *duration, completeRate: *completeRate, staleEvery: historyStaleEvery, movedEvery: historyMovedEvery, withheldEvery: historyWithheldEvery,
		storedEvery: historyStoredEvery, storedLongest: historyStoredLongest, now: time.Now, sleep: sleepUntil, lg: newLogger("results-history-window")}
	if pg != "" {
		if _, ok := parsePG(pg); !ok {
			return fmt.Errorf("-pg-file holds %s, which is not a Postgres URL", redactPG(pg))
		}
		pool, err := pgxpool.New(ctx, pg)
		if err != nil {
			return fmt.Errorf("connect to the copy's database: %w", err)
		}
		defer pool.Close()
		w.tips = historyTipsOf(pool)
	}
	start := time.Now().Add(*warmup)
	if !sleepUntil(ctx, start) {
		return ctx.Err()
	}
	rec := w.run(ctx, start)
	if err := writeIndentedJSON(*out, rec); err != nil {
		return err
	}
	told := 0
	for _, s := range rec.Steps {
		if s.Told {
			told++
		}
	}
	w.lg.Printf("wrote %s: %d steps (%d moves told), %d result writes, %d reads", *out, len(rec.Steps), told, len(rec.Results), len(rec.Reads))
	return nil
}
