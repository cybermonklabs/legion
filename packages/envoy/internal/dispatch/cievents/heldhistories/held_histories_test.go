//go:build testhooks

package heldhistories_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cirepairs"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/webhooktest"
)

const (
	historyOwner, historyName = "example-org", "example-repo"
	historyRepo               = historyOwner + "/" + historyName
	historySecret             = "history-secret"
	historySeed               = 7
	drawnHistories            = 120
	historyParts              = 8
	oddParts                  = 1
	evenParts                 = 2
	historiesLast             = 34 * time.Hour
)

type historyJob struct {
	id               int64
	name, conclusion string
	start, end       time.Time
	kept             bool
}

type historyAttempt struct {
	start, end time.Time
	jobs       []historyJob
}

func (a historyAttempt) conclusion() string {
	if slices.ContainsFunc(a.jobs, func(j historyJob) bool { return j.conclusion == "failure" }) {
		return "failure"
	}
	return "success"
}

type historyWorkflow struct {
	run, suite int64
	attempts   []historyAttempt
	staleUntil time.Time
}

type historyMessage struct {
	event, action, object, what string
	at, arrives                 time.Time
	body                        map[string]any
	lost                        bool
}

type ciHistory struct {
	name, sha string
	number    int
	workflows []historyWorkflow
	messages  []historyMessage
	lastEnd   time.Time

	leaves, returns time.Time
	pushed          bool

	heard, freed time.Time
	held, listed bool
	settled      *bool
}

func historyTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func ended(object map[string]any, now, end time.Time, conclusion, endField string) map[string]any {
	object["status"], object["conclusion"] = "in_progress", nil
	if !now.Before(end) {
		object["status"], object["conclusion"], object[endField] = "completed", conclusion, historyTime(end)
	}
	return object
}

func historyActions() map[string]any { return map[string]any{"id": 15368, "slug": "github-actions"} }

func (w historyWorkflow) current(now time.Time) int {
	at := -1
	for i, a := range w.attempts {
		if !a.start.After(now) {
			at = i
		}
	}
	return at
}

func (w historyWorkflow) runObject(sha string, attempt int, now time.Time) map[string]any {
	a := w.attempts[attempt]
	return ended(map[string]any{"id": w.run, "name": "CI", "run_attempt": attempt + 1, "check_suite_id": w.suite, "head_sha": sha, "head_branch": "feature",
		"path": fmt.Sprintf(".github/workflows/ci-%d.yaml", w.run), "event": "pull_request", "run_started_at": historyTime(a.start), "updated_at": historyTime(a.start),
		"created_at": historyTime(w.attempts[0].start), "html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", historyRepo, w.run),
		"repository": historyRepository()}, now, a.end, a.conclusion(), "updated_at")
}

func (w historyWorkflow) suiteObject(sha string, attempt int, now time.Time) map[string]any {
	a, updated := w.attempts[attempt], w.attempts[attempt].start
	if attempt > 0 {
		updated = w.attempts[attempt-1].end
	}
	return ended(map[string]any{"id": w.suite, "head_sha": sha, "head_branch": "feature", "app": historyActions(), "latest_check_runs_count": len(a.shown(now)),
		"created_at": historyTime(w.attempts[0].start), "updated_at": historyTime(updated)}, now, a.end, a.conclusion(), "updated_at")
}

func (a historyAttempt) shown(now time.Time) (jobs []historyJob) {
	for _, j := range a.jobs {
		if !j.start.After(now) {
			jobs = append(jobs, j)
		}
	}
	return jobs
}

func (w historyWorkflow) checkObject(sha string, j historyJob, now time.Time) map[string]any {
	return ended(map[string]any{"id": j.id, "name": j.name, "head_sha": sha, "started_at": historyTime(j.start), "completed_at": nil,
		"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", historyRepo, w.run, j.id), "app": historyActions(),
		"output":      map[string]any{"title": nil, "summary": nil},
		"check_suite": map[string]any{"id": w.suite, "head_branch": "feature", "head_sha": sha, "created_at": historyTime(w.attempts[0].start)}},
		now, j.end, j.conclusion, "completed_at")
}

func (w historyWorkflow) jobObject(sha string, attempt int, j historyJob, now time.Time) map[string]any {
	return ended(map[string]any{"id": j.id, "run_id": w.run, "run_attempt": attempt + 1, "name": j.name, "head_sha": sha, "started_at": historyTime(j.start),
		"completed_at": nil, "html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", historyRepo, w.run, j.id)}, now, j.end, j.conclusion, "completed_at")
}

func historyRepository() map[string]any {
	return map[string]any{"id": 4207, "name": historyName, "full_name": historyRepo, "owner": map[string]any{"login": historyOwner}, "default_branch": "main"}
}

func (h *ciHistory) tell(lost func(attempt int, event, action string) bool, late func() time.Duration) {
	for _, w := range h.workflows {
		for i, a := range w.attempts {
			say := func(event, action string, at time.Time, name string, body map[string]any) {
				if event != contracts.GithubWorkflowJob {
					body["pull_requests"] = []any{map[string]any{"number": h.number, "head": map[string]any{"sha": h.sha, "ref": "feature"}, "base": map[string]any{"ref": "main"}}}
				}
				h.messages = append(h.messages, historyMessage{event: event, action: action, object: event, at: at, arrives: at.Add(late()), body: body,
					what: strings.TrimSpace(fmt.Sprintf("run %d attempt %d %s %s %s", w.run, i+1, event, action, name)), lost: lost(i+1, event, action)})
			}
			say(contracts.GithubWorkflowRun, "in_progress", a.start, "", w.runObject(h.sha, i, a.start))
			for _, j := range a.jobs {
				if !j.kept {
					say(contracts.GithubWorkflowJob, "in_progress", j.start, j.name, w.jobObject(h.sha, i, j, j.start))
					say(contracts.GithubCheckRun, "created", j.start, j.name, w.checkObject(h.sha, j, j.start))
				}
				at := j.end
				if j.kept {
					at = a.start.Add(time.Second)
				}
				say(contracts.GithubWorkflowJob, "completed", at, j.name, w.jobObject(h.sha, i, j, j.end))
				say(contracts.GithubCheckRun, "completed", at, j.name, w.checkObject(h.sha, j, j.end))
				h.lastEnd = maxTime(h.lastEnd, j.end)
			}
			say(contracts.GithubWorkflowRun, "completed", a.end, "", w.runObject(h.sha, i, a.end))
			say(contracts.GithubCheckSuite, "completed", a.end, "", w.suiteObject(h.sha, i, a.end))
			h.lastEnd = maxTime(h.lastEnd, a.end)
		}
	}
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (h *ciHistory) results() map[string]string {
	want := map[string]string{}
	for _, w := range h.workflows {
		for _, j := range w.attempts[len(w.attempts)-1].jobs {
			want[j.name] = j.conclusion
		}
	}
	return want
}

func (h *ciHistory) lostMessages() []string {
	var lost []string
	for _, m := range h.messages {
		if m.lost {
			lost = append(lost, m.what)
		}
	}
	return lost
}

func newHistory(number int, name string) *ciHistory {
	return &ciHistory{name: name, number: number, sha: fmt.Sprintf("4e1d%036x", number)}
}

func (h *ciHistory) workflow(index int) historyWorkflow {
	return historyWorkflow{run: int64(h.number*100 + index), suite: int64(h.number*100 + 50 + index)}
}

func (h *ciHistory) jobID(workflow, attempt, job int) int64 {
	return int64(h.number)*10000 + int64(workflow*1000+attempt*100+job)
}

func drawHistory(rng *rand.Rand, number int, began time.Time) *ciHistory {
	h := newHistory(number, fmt.Sprintf("history %d", number))
	seconds := func(from, to int) time.Duration { return time.Duration(from+rng.IntN(to-from+1)) * time.Second }
	for index := range 1 + rng.IntN(3) {
		w := h.workflow(index)
		start, jobs := began.Add(seconds(0, 3600)), 1+rng.IntN(4)
		for attempt := range 1 + rng.IntN(3) {
			a := historyAttempt{start: start}
			failedAlone := attempt > 0 && w.attempts[attempt-1].conclusion() == "failure" && rng.IntN(2) == 0
			for j := range jobs {
				job := historyJob{id: h.jobID(index, attempt, j), name: fmt.Sprintf("w%d-job%d", index, j), conclusion: []string{"success", "success", "failure"}[rng.IntN(3)]}
				job.start = a.start.Add(seconds(1, 10))
				job.end = job.start.Add(seconds(0, 300))
				if rng.IntN(20) == 0 {
					job.end = job.start.Add(seconds(3*3600, 7*3600))
				}
				if failedAlone && w.attempts[attempt-1].jobs[j].conclusion == "success" {
					before := w.attempts[attempt-1].jobs[j]
					job.conclusion, job.start, job.end, job.kept = before.conclusion, before.start, before.end, true
				}
				a.end = maxTime(a.end, job.end)
				a.jobs = append(a.jobs, job)
			}
			a.end = maxTime(a.end, a.start).Add(seconds(0, 2))
			w.attempts = append(w.attempts, a)
			if start = a.end.Add(seconds(5, 600)); rng.IntN(3) == 0 {
				start = a.end.Add(-time.Second)
			}
		}
		h.workflows = append(h.workflows, w)
	}
	share, wait := []float64{0, 0.1, 0.3, 0.6}[rng.IntN(4)], []int{0, 10, 600}[rng.IntN(3)]
	h.tell(func(int, string, string) bool { return rng.Float64() < share }, func() time.Duration { return seconds(0, wait) })
	return h
}

func namedHistories(began time.Time) []*ciHistory {
	at := func(minutes int) time.Time { return began.Add(time.Duration(minutes) * time.Minute) }
	soon := func() time.Duration { return time.Second }
	attempt := func(h *ciHistory, number, from, to int, conclusion string) historyAttempt {
		return historyAttempt{start: at(from), end: at(to), jobs: []historyJob{
			{id: h.jobID(0, number, 0), name: "w0-job0", conclusion: "success", start: at(from).Add(5 * time.Second), end: at(to).Add(-time.Second)},
			{id: h.jobID(0, number, 1), name: "w0-job1", conclusion: conclusion, start: at(from).Add(5 * time.Second), end: at(to).Add(-time.Second)}}}
	}
	history := func(number int, name string, build func(h *ciHistory, w *historyWorkflow), lost func(attempt int, event, action string) bool) *ciHistory {
		h := newHistory(number, name)
		w := h.workflow(0)
		build(h, &w)
		h.workflows = []historyWorkflow{w}
		h.tell(lost, soon)
		return h
	}
	late := history(901, "a check run starts after its suite's end, and its own end is lost", func(h *ciHistory, w *historyWorkflow) {
		a := attempt(h, 0, 0, 5, "success")
		a.jobs = append(a.jobs, historyJob{id: h.jobID(0, 0, 9), name: "w0-late", conclusion: "failure", start: at(6), end: at(8)})
		w.attempts = []historyAttempt{a}
	}, func(int, string, string) bool { return false })
	for i, m := range late.messages {
		late.messages[i].lost = strings.HasSuffix(m.what, "completed w0-late")
	}
	return []*ciHistory{late,
		history(902, "of a re-run no job, no check run and no suite completion arrives", func(h *ciHistory, w *historyWorkflow) {
			w.attempts = []historyAttempt{attempt(h, 0, 0, 5, "success"), attempt(h, 1, 20, 25, "failure")}
		}, func(attempt int, event, _ string) bool { return attempt == 2 && event != contracts.GithubWorkflowRun }),
		history(903, "a list still carries the attempt before", func(h *ciHistory, w *historyWorkflow) {
			w.attempts = []historyAttempt{attempt(h, 0, 0, 5, "success"), attempt(h, 1, 20, 25, "failure")}
			w.staleUntil = at(42)
		}, func(attempt int, _, action string) bool { return attempt == 2 && action == "completed" }),
		history(904, "a run is silent for seven hours, and then its end is lost", func(h *ciHistory, w *historyWorkflow) {
			w.attempts = []historyAttempt{attempt(h, 0, 0, 420, "failure")}
		}, func(_ int, _, action string) bool { return action == "completed" }),
		history(905, "the pull request is closed while its run goes on, and opened again", func(h *ciHistory, w *historyWorkflow) {
			w.attempts = []historyAttempt{attempt(h, 0, 0, 30, "failure")}
			h.leaves, h.returns = at(10), at(180)
		}, func(_ int, _, action string) bool { return action == "completed" }),
		history(906, "a push moves the pull request on while a run goes on, and another makes the commit its head again", func(h *ciHistory, w *historyWorkflow) {
			w.attempts = []historyAttempt{attempt(h, 0, 0, 30, "failure")}
			h.leaves, h.returns, h.pushed = at(10), at(180), true
		}, func(_ int, _, action string) bool { return action == "completed" }),
	}
}

type historyRig struct {
	t         *testing.T
	pool      *store.Pool
	js        natsgo.JetStreamContext
	route     http.Handler
	record    *cirecordtest.Store
	reader    *cistore.Reader
	fold      *cirepairs.Repairs
	step      *cievents.RepairStep
	histories []*ciHistory
	epochs    map[string]int64
	read      map[string]uint64

	mu  sync.Mutex
	now time.Time
}

func (rig *historyRig) clock() time.Time {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return rig.now
}

func newHistoryRig(t *testing.T, histories []*ciHistory, serving bool) *historyRig {
	t.Helper()
	rig := &historyRig{t: t, pool: storetest.Open(t).Pool, histories: histories, epochs: map[string]int64{}, read: map[string]uint64{}}
	cieventstest.ServeForTest(t, rig.pool)
	rig.exec(`update ci_lane_controls set serving = $1`, serving)
	_, url := testnats.Start(t)
	client := envoybustest.TestClient(t, url, envoybustest.Answered(t, envoybustest.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	rig.js = js
	config := envoybustest.StreamConfig()
	config.Replicas, config.MaxBytes = 1, 256<<20
	if _, err := js.AddStream(&config); err != nil {
		t.Fatal(err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	for _, stream := range []string{cievidence.CopiesStream, testnatsstream.NotificationsStream} {
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Fatal(err)
		}
		rig.epochs[stream] = envoybustest.StreamEpoch(info.Created)
	}
	rig.record = cirecordtest.OpenStore(t, envoybustest.Fixture(client.Connection()), cirecordtest.WithReplicas(1), cirecordtest.WithTTL(time.Hour),
		cirecordtest.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err := rig.record.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if rig.reader, err = cistore.OpenReader(testwait.Context(t), client.Connection(), js); err != nil {
		t.Fatal(err)
	}
	epoch := func(context.Context) (int64, error) { return rig.epochs[cievidence.CopiesStream], nil }
	rig.route = webhooktest.GitHubHandler(historySecret, "@legion", "", client, rig.record,
		webhooktest.WithCICopies(true, func() int64 { return rig.epochs[cievidence.CopiesStream] }, epoch))
	quiet := slog.New(slog.DiscardHandler)
	rig.fold = cirepairs.New(nil, rig.record, "", quiet)

	_, key := githubtest.Key(t)
	github := githubtest.NewCounter(t, githubtest.Spec{Handle: rig.gitHub})
	app, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.histories", PEM: key}, github.URL(), githubapp.WithHTTPClient(github.HTTPClient(githubrate.CallerOf)),
		githubapp.WithRateCounter(githubrate.NewCounter()), githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	if err != nil {
		t.Fatal(err)
	}
	publisher := &lanerepair.Publisher{Bus: client, GitHub: app, Readers: cievents.Readers()}
	publisher.Now = rig.clock
	rig.step = cievents.NewRepairStep(rig.pool, publisher, cievents.DefaultWaits, quiet, metrics.New())
	rig.step.Now, rig.step.ReadPace, rig.step.ListenerRequests = rig.clock, time.Millisecond, rig.requests
	for _, h := range histories {
		rig.exec(`insert into pull_request_heads (repo, number, head_sha, state) values ($1, $2, $3, 'open')`, historyRepo, h.number, h.sha)
	}
	return rig
}

func (rig *historyRig) exec(sql string, args ...any) {
	rig.t.Helper()
	if _, err := rig.pool.Exec(rig.t.Context(), sql, args...); err != nil {
		rig.t.Fatalf("%v\n%s", err, sql)
	}
}

func (rig *historyRig) settles(h *ciHistory) (cistore.State, bool) {
	state, held, err := rig.reader.Head(context.Background(), historyOwner, historyName, strconv.Itoa(h.number), h.sha)
	if err != nil {
		rig.t.Errorf("%s: read the listener's record: %v", h.name, err)
	}
	return state, !held || cirecordtest.SettlementReady(state)
}

func (rig *historyRig) settlesSinceTheLastNews(h *ciHistory) bool {
	if h.settled == nil {
		_, settles := rig.settles(h)
		h.settled = &settles
	}
	return *h.settled
}

func (rig *historyRig) requests(context.Context) (asked []contracts.CIReadRequest, _ error) {
	now := rig.clock()
	for _, h := range rig.histories {
		if !h.heard.Add(10*time.Minute).After(now) && !rig.settlesSinceTheLastNews(h) {
			asked = append(asked, contracts.CIReadRequest{Head: contracts.CIHead{Owner: historyOwner, Repo: historyName, Number: strconv.Itoa(h.number), SHA: h.sha},
				Revision: 1, Created: h.heard.Add(10 * time.Minute)})
		}
	}
	return asked, nil
}

func (rig *historyRig) deliver(m historyMessage) {
	rig.t.Helper()
	raw, err := json.Marshal(map[string]any{"action": m.action, "repository": historyRepository(), m.object: m.body})
	if err != nil {
		rig.t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(historySecret))
	_, _ = mac.Write(raw)
	request := httptest.NewRequestWithContext(rig.t.Context(), http.MethodPost, "/webhook/github", bytes.NewReader(raw))
	request.Header.Set("X-GitHub-Delivery", m.what)
	request.Header.Set("X-GitHub-Event", m.event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	request.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
	request.Header.Set("X-GitHub-Hook-Installation-Target-ID", "42")
	response := httptest.NewRecorder()
	if rig.route.ServeHTTP(response, request); response.Code != http.StatusOK {
		rig.t.Fatalf("the listener answers %s with %d: %s", m.what, response.Code, response.Body)
	}
}

func (rig *historyRig) takeIn(stream string, published func(i int) time.Time, also func(subject string, data []byte)) {
	rig.t.Helper()
	info, err := rig.js.StreamInfo(stream)
	if err != nil {
		rig.t.Fatal(err)
	}
	var raws []cievents.Raw
	for seq := rig.read[stream] + 1; seq <= info.State.LastSeq; seq++ {
		stored, err := rig.js.GetMsg(stream, seq)
		if err != nil {
			rig.t.Fatalf("read message %d of %s: %v", seq, stream, err)
		}
		if stream == testnatsstream.NotificationsStream && stored.Subject != contracts.GithubCIRepairSubject(historyOwner, historyName) {
			continue
		}
		raws = append(raws, cievents.Raw{Stream: stream, Subject: stored.Subject, Data: stored.Data, StreamEpoch: rig.epochs[stream], StreamSeq: seq,
			PublishedAt: published(len(raws))})
		if also != nil {
			also(stored.Subject, stored.Data)
		}
	}
	rig.read[stream] = info.State.LastSeq
	for batch := range slices.Chunk(raws, 100) {
		cieventstest.Apply(rig.t, rig.pool, batch...)
	}
}

func (rig *historyRig) movePullRequests(at time.Time) {
	rig.t.Helper()
	for _, h := range rig.histories {
		state, head, moved := "open", h.sha, h.returns
		switch {
		case h.leaves.IsZero() || at.Before(h.leaves):
			continue
		case at.Before(h.returns) && h.pushed:
			head, moved = strings.Repeat("9", 40), h.leaves
			rig.exec(`insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, $4) on conflict do nothing`,
				historyRepo, h.number, h.sha, h.leaves)
		case at.Before(h.returns):
			state, moved = "closed", h.leaves
		}
		rig.exec(`update pull_request_heads set state = $3, head_sha = $4, event_at = $5 where repo = $1 and number = $2`, historyRepo, h.number, state, head, moved)
	}
}

func (rig *historyRig) pass(at time.Time, waiting []historyMessage, of map[string]*ciHistory) []historyMessage {
	rig.t.Helper()
	arrived := 0
	for arrived < len(waiting) && !waiting[arrived].arrives.After(at) {
		rig.deliver(waiting[arrived])
		h := of[waiting[arrived].what]
		h.heard, h.settled = waiting[arrived].arrives, nil
		arrived++
	}
	rig.takeIn(cievidence.CopiesStream, func(i int) time.Time { return waiting[min(i, arrived-1)].arrives }, nil)
	rig.mu.Lock()
	since := at.Sub(rig.now)
	rig.now = at
	rig.mu.Unlock()
	const away = 1_000_000 * time.Hour
	for _, part := range []time.Duration{away, since - away} {
		rig.exec(`update github_send_allowances set minute = minute - $1::bigint * interval '1 microsecond'`, part.Microseconds())
	}
	for _, durable := range []string{envoybustest.DispatchCICopiesPosition, cievidence.NotificationsDurable} {
		rig.exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at, fetched_published_at)
			values ($1, 0, $2, 0, $3, $3, $3) on conflict (durable, worker) do update set fetched_published_at = excluded.fetched_published_at,
				last_commit_at = excluded.last_commit_at`, durable, rig.epochs[cievidence.CopiesStream], at)
	}
	rig.movePullRequests(at)
	rig.step.Run(rig.t.Context(), time.Now().Add(time.Minute))
	rig.takeIn(testnatsstream.NotificationsStream, func(int) time.Time { return at }, func(subject string, data []byte) {
		if outcome := rig.fold.Fold(rig.t.Context(), subject, data); outcome != eventline.AckAck {
			rig.t.Fatalf("the listener does not take an answer of the repair: %v\n%s", outcome, data)
		}
		for _, h := range rig.histories {
			if bytes.Contains(data, []byte(h.sha)) {
				h.settled = nil
			}
		}
	})
	rows, err := rig.pool.Query(rig.t.Context(), `select head_sha from ci_silent_commits where held or requested`)
	if err != nil {
		rig.t.Fatal(err)
	}
	defer rows.Close()
	held := map[string]bool{}
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			rig.t.Fatal(err)
		}
		held[sha] = true
	}
	if err := rows.Err(); err != nil {
		rig.t.Fatal(err)
	}
	for _, h := range rig.histories {
		h.held = h.held || held[h.sha]
	}
	return waiting[arrived:]
}

func (rig *historyRig) free(h *ciHistory) (record, listener bool) {
	rig.t.Helper()
	head, err := cievents.StoreReader{Queryer: rig.pool}.Read(rig.t.Context(), historyRepo, h.sha)
	if err != nil {
		rig.t.Fatal(err)
	}
	_, settles := rig.settles(h)
	return !head.Known || head.Whole(), settles
}

func (rig *historyRig) holds(h *ciHistory) string {
	rig.t.Helper()
	head, err := cievents.StoreReader{Queryer: rig.pool}.Read(rig.t.Context(), historyRepo, h.sha)
	if err != nil {
		rig.t.Fatal(err)
	}
	var row, needs string
	if err := rig.pool.QueryRow(rig.t.Context(), `select coalesce((select to_jsonb(c)::text from ci_silent_commits c where c.head_sha = $1), 'no row'),
		coalesce((select jsonb_agg(to_jsonb(n))::text from ci_repair_needs n where n.head_sha = $1), 'no need')`, h.sha).Scan(&row, &needs); err != nil {
		rig.t.Fatal(err)
	}
	state, _ := rig.settles(h)
	return fmt.Sprintf("Dispatch misses %+v. The silent commit: %s. Needs: %s. The listener: %+v", head.Missing, row, needs, state)
}

func (rig *historyRig) found(h *ciHistory) (record, listener map[string]string) {
	rig.t.Helper()
	head, err := cievents.StoreReader{Queryer: rig.pool}.Read(rig.t.Context(), historyRepo, h.sha)
	if err != nil {
		rig.t.Fatal(err)
	}
	record, listener = map[string]string{}, map[string]string{}
	newest := map[string]int64{}
	for _, run := range head.Runs {
		if run.ID > newest[run.Name] {
			newest[run.Name], record[run.Name] = run.ID, string(run.Conclusion)
		}
	}
	state, _ := rig.settles(h)
	for name, check := range state.Checks {
		listener[name] = check.Conclusion
	}
	return record, listener
}

var (
	historyPath  = regexp.MustCompile(`^/repos/` + historyRepo + `/(.+)$`)
	historyAsked = regexp.MustCompile(`(h\d+):object\(oid:\$(\w+)\)\{\.\.\. on Commit\{checkSuites\(`)
)

func (rig *historyRig) gitHub(w http.ResponseWriter, r *http.Request) {
	now := rig.clock()
	answer := func(body any) { _ = json.NewEncoder(w).Encode(body) }
	list := func(member string, objects []any) {
		answer(map[string]any{"total_count": len(objects), member: objects})
	}
	switch path := r.URL.Path; {
	case strings.HasSuffix(path, "/installation"):
		answer(map[string]any{"id": 1, "app_slug": "histories", "permissions": map[string]any{"checks": "read", "actions": "read", "statuses": "read", "metadata": "read"}})
		return
	case strings.HasSuffix(path, "/access_tokens"):
		w.WriteHeader(http.StatusCreated)
		answer(map[string]any{"token": "ghs_histories", "expires_at": historyTime(time.Now().Add(time.Hour)), "permissions": map[string]any{"checks": "read", "metadata": "read"}})
		return
	case path == "/rate_limit":
		limit := map[string]any{"limit": 15000, "used": 1, "remaining": 14999, "reset": time.Now().Add(time.Hour).Unix()}
		answer(map[string]any{"resources": map[string]any{"core": limit, "graphql": limit}})
		return
	case path == "/graphql":
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			rig.t.Errorf("decode a query: %v", err)
		}
		commits := map[string]any{}
		for _, asked := range historyAsked.FindAllStringSubmatch(request.Query, -1) {
			nodes := []any{}
			for _, wf := range rig.at(request.Variables[asked[2]]).workflows {
				if at := wf.current(now); at >= 0 {
					suite := wf.suiteObject("", at, now)
					conclusion, _ := suite["conclusion"].(string)
					nodes = append(nodes, map[string]any{"databaseId": wf.suite, "status": strings.ToUpper(suite["status"].(string)), "conclusion": strings.ToUpper(conclusion),
						"updatedAt": suite["updated_at"], "app": map[string]any{"databaseId": 15368}})
				}
			}
			commits[asked[1]] = map[string]any{"checkSuites": map[string]any{"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}}}
		}
		if len(commits) == 0 {
			rig.t.Errorf("the repair sends a query that is no question about suites: %s", request.Query)
		}
		answer(map[string]any{"data": map[string]any{"r0": commits, "rateLimit": map[string]any{"cost": 1}}})
		return
	}
	found := historyPath.FindStringSubmatch(r.URL.Path)
	if found == nil {
		rig.t.Errorf("GitHub is asked for %s", r.URL)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	parts := strings.Split(found[1], "/")
	id := func(part int) int64 {
		n, err := strconv.ParseInt(parts[part], 10, 64)
		if err != nil {
			rig.t.Errorf("GitHub is asked for %s", r.URL)
		}
		return n
	}
	var objects []any
	switch {
	case parts[0] == "commits" && len(parts) == 3:
		h := rig.at(parts[1])
		for _, wf := range h.workflows {
			at := wf.current(now)
			if at < 0 {
				continue
			}
			if parts[2] == "check-suites" {
				objects = append(objects, wf.suiteObject(h.sha, at, now))
				continue
			}
			for _, j := range wf.attempts[at].shown(now) {
				objects = append(objects, wf.checkObject(h.sha, j, now))
			}
		}
		list(strings.ReplaceAll(parts[2], "-", "_"), objects)
		return
	case found[1] == "actions/runs":
		h := rig.at(r.URL.Query().Get("head_sha"))
		for _, wf := range h.workflows {
			at := wf.current(now)
			if now.Before(wf.staleUntil) {
				at = 0
			}
			if at >= 0 {
				objects = append(objects, wf.runObject(h.sha, at, now))
			}
		}
		rig.mu.Lock()
		h.listed = h.listed || !now.Before(h.lastEnd)
		rig.mu.Unlock()
		list("workflow_runs", objects)
		return
	}
	for _, h := range rig.histories {
		for _, wf := range h.workflows {
			at := wf.current(now)
			if at < 0 {
				continue
			}
			switch {
			case parts[0] == "check-suites" && id(1) == wf.suite && len(parts) == 2:
				answer(wf.suiteObject(h.sha, at, now))
				return
			case parts[0] == "check-suites" && id(1) == wf.suite && len(parts) == 3:
				for _, j := range wf.attempts[at].shown(now) {
					objects = append(objects, wf.checkObject(h.sha, j, now))
				}
				list("check_runs", objects)
				return
			case parts[0] == "actions" && parts[1] == "runs" && id(2) == wf.run && len(parts) == 3:
				answer(wf.runObject(h.sha, at, now))
				return
			case parts[0] == "actions" && parts[1] == "runs" && id(2) == wf.run && len(parts) == 5 && id(4) <= int64(at+1):
				answer(wf.runObject(h.sha, int(id(4))-1, now))
				return
			case parts[0] == "check-runs", parts[0] == "actions" && parts[1] == "jobs":
				for attempt, a := range wf.attempts[:at+1] {
					for _, j := range a.shown(now) {
						if parts[0] == "check-runs" && j.id == id(1) {
							answer(wf.checkObject(h.sha, j, now))
							return
						}
						if parts[0] == "actions" && j.id == id(2) {
							answer(wf.jobObject(h.sha, attempt, j, now))
							return
						}
					}
				}
			}
		}
	}
	rig.t.Errorf("GitHub is asked for %s at %s, and holds nothing of it", r.URL, now)
	w.WriteHeader(http.StatusNotFound)
	answer(map[string]any{"message": "Not Found"})
}

func (rig *historyRig) at(sha string) *ciHistory {
	for _, h := range rig.histories {
		if h.sha == sha {
			return h
		}
	}
	rig.t.Errorf("GitHub is asked about commit %q, which no history has", sha)
	return &ciHistory{}
}

// Whatever messages of GitHub are lost, late or out of order, neither Dispatch's record nor the listener's holds a
// commit once the repair has nothing left to read, and both show GitHub's results where the commit was read whole.
// Where it was not, no side knew of an attempt or a workflow, and nobody ever held the commit. The passes of an hour
// are counted by the database's own clock, which stands still beside the histories' clock, so each step moves the
// passes back. One rig for all the histories takes minutes, so each part has a share of them on servers of its own. The
// histories that end early are together, since a part goes on in half-hour steps once it holds no commit for an hour.
// The even parts are a test of their own, which another Bazel target runs, so that each target keeps to its 60 seconds.
// Controls: no whole read; a question that finds a run still going counts as one of the three reads.
func TestEachHeldCommitIsReadUntilNeitherSideHoldsIt(t *testing.T) { followParts(t, oddParts) }

func TestEachHeldCommitOfTheEvenPartsIsReadUntilNeitherSideHoldsIt(t *testing.T) {
	followParts(t, evenParts)
}

// Mutant: both halves are the odd parts.
func TestTheOddAndTheEvenPartsHoldEveryHistoryOnce(t *testing.T) {
	t.Parallel()
	began := historiesBegan()
	var followed, want []string
	for _, part := range slices.Concat(partsFrom(oddParts, began), partsFrom(evenParts, began)) {
		for _, h := range part.histories {
			followed = append(followed, h.name)
		}
	}
	for _, h := range namedHistories(began) {
		want = append(want, h.name)
	}
	for number := range drawnHistories {
		want = append(want, fmt.Sprintf("history %d", number+1))
	}
	slices.Sort(followed)
	slices.Sort(want)
	if !slices.Equal(followed, want) {
		t.Fatalf("the two halves hold %d histories, want each of these %d once:\n%q\n%q", len(followed), len(want), followed, want)
	}
}

func historiesBegan() time.Time {
	return time.Now().UTC().Truncate(time.Second).Add(-historiesLast - time.Hour)
}

type historyPart struct {
	number    int
	histories []*ciHistory
}

func partsFrom(first int, began time.Time) (parts []historyPart) {
	rng := rand.New(rand.NewPCG(historySeed, historySeed))
	histories := namedHistories(began)
	for number := range drawnHistories {
		histories = append(histories, drawHistory(rng, number+1, began))
	}
	slices.SortStableFunc(histories, func(a, b *ciHistory) int { return a.lastEnd.Compare(b.lastEnd) })
	share, number := (len(histories)+historyParts-1)/historyParts, 0
	for mine := range slices.Chunk(histories, share) {
		if number++; number%2 == first%2 {
			parts = append(parts, historyPart{number, mine})
		}
	}
	return parts
}

func followParts(t *testing.T, first int) {
	t.Parallel()
	began := historiesBegan()
	for _, part := range partsFrom(first, began) {
		serving, readers := part.number%4 < 2, "the legacy readers"
		if serving {
			readers = "the stored evidence"
		}
		t.Run(fmt.Sprintf("part %d of %d, while %s serve", part.number, historyParts, readers), func(t *testing.T) {
			t.Parallel()
			followHistories(t, part.histories, began, historiesLast, serving)
		})
	}
}

func followHistories(t *testing.T, histories []*ciHistory, began time.Time, lasts time.Duration, serving bool) {
	t.Helper()
	rig := newHistoryRig(t, histories, serving)
	of := map[string]*ciHistory{}
	var waiting []historyMessage
	lost := 0
	for _, h := range histories {
		for _, m := range h.messages {
			if of[m.what] = h; m.lost {
				lost++
				continue
			}
			waiting = append(waiting, m)
		}
	}
	slices.SortStableFunc(waiting, func(a, b historyMessage) int { return a.arrives.Compare(b.arrives) })
	t.Logf("%d histories with %d messages, of which %d are lost", len(histories), len(waiting)+lost, lost)
	for at, quietFrom := began, began.Add(14*time.Hour); !at.After(began.Add(lasts)); {
		waiting = rig.pass(at, waiting, of)
		for _, h := range histories {
			if h.freed.IsZero() && !at.Before(h.lastEnd) && rig.settlesSinceTheLastNews(h) {
				if record, listener := rig.free(h); record && listener {
					h.freed = at
				}
			}
		}
		held := func(h *ciHistory) bool { return h.freed.IsZero() || at.Sub(h.freed) < time.Hour }
		if len(waiting) == 0 && at.Before(quietFrom) && !slices.ContainsFunc(histories, held) {
			quietFrom = at
		}
		if at = at.Add(5 * time.Minute); at.After(quietFrom) {
			at = at.Add(25 * time.Minute)
		}
	}
	if len(waiting) != 0 {
		t.Fatalf("%d messages never arrived", len(waiting))
	}

	unknown, longest := 0, time.Duration(0)
	for _, h := range histories {
		lost := strings.Join(h.lostMessages(), "; ")
		if record, listener := rig.free(h); !record || !listener {
			t.Errorf("%s: the commit is free in Dispatch's record %t and in the listener's %t.\n%s\nLost: %s", h.name, record, listener, rig.holds(h), lost)
			continue
		}
		if waited := h.freed.Sub(h.lastEnd); waited > longest {
			longest = waited
			t.Logf("%s: free %s after its last run's end, the longest so far", h.name, waited)
		}
		want := h.results()
		record, listener := rig.found(h)
		if maps.Equal(record, want) && maps.Equal(listener, want) {
			continue
		}
		if h.listed || h.held {
			t.Errorf("%s: read whole %t, held %t, and Dispatch's record says %v, the listener's %v, want %v. Lost: %s", h.name, h.listed, h.held, record, listener, want, lost)
			continue
		}
		unknown++
		t.Logf("%s: never held and never read, and lacks results: Dispatch's record says %v, the listener's %v, GitHub %v. Lost: %s", h.name, record, listener, want, lost)
	}
	t.Logf("%d of %d commits lack an attempt or a workflow that no side knew of", unknown, len(histories))
}
