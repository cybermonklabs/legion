package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"

	dispatchlive "github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/loadtest/githubfake"
	"github.com/sjawhar/envoy/natsconn"
)

// The merges driver of loadgen run (-merges-per-day). While the run's delivery views are open on
// GET /ws/live, it publishes the envelopes of one merge for each arrival of an open-loop Poisson
// process: a pull_request envelope that closes an open head of the copy as merged, by an author of
// the copy's delivery population, and the completed run of the deploy workflow that
// DeliverySettings names, for the merge's commit (githubfake.MergeCommitSHA). Before it publishes
// a merge it tells the GitHub fake of it (githubfake.TellMerge), so the server's read of the pull
// request that completes the merge finds it merged by that author. Each envelope is built by the
// listener's normalizer (contracts.GithubEnvelope), so its payload's kind is pr or workflow as
// Dispatch's intake routes it, and published to the notification stream over JetStream on the
// subject the normalizer gives, under a Nats-Msg-Id of its own. Every merge is in the deploy
// repository, which every view's filter names, so each merge marks each view: the live hub's worst
// overlap. The run writes what it published and what the stream acknowledged to the step's
// merges.json, from which the judge reads hub.merges.unacked and the GitHub requests of each
// changed head.

// mergesFile is the step file of the merges driver's record (mergesRecord).
const mergesFile = "merges.json"

// mergesPerDayTenfold is ten times the 145 merges a day of the window the live hub was read at:
// one merge each 59.6 s on average.
const mergesPerDayTenfold = 1450

// mergeViewsPerMultiple is the delivery views a run holds for each multiple of the copy: 200 at
// multiple 10, where at 1,450 merges a day and a recompute at the p95 limit of 0.3 s the hub's one
// worker is busy for the whole of each second, so a hub that meets its limits is at its edge.
const mergeViewsPerMultiple = 20

// mergeViewDays is each delivery view's window: from that many days before the run to a day past
// it, so every merge of the run falls inside it. Each view's from is a second earlier than the one
// before, which gives each its own key, since the hub shares one recompute between identical
// views.
const mergeViewDays = 7

// mergeAckWait is how long the driver waits for the stream's acknowledgements once the window's
// last merge is sent.
const mergeAckWait = time.Minute

// mergeActor is the Dispatch identity the driver reads the copy's delivery settings and holds its
// delivery views as.
const mergeActor = "loadgen-merges"

// mergeLabels are the labels each merged pull request carries: GitHub's classifier marks a pull
// request of the deploy repository that is no task "non-task", which keeps it in the delivery
// population (delivery.IsTaskPR), and every merge is one of the deploy repository.
var mergeLabels = []string{"non-task"}

// mergesRecord is merges.json: the rate, the deploy repository and workflow the merges named, the
// open heads they closed, the views the run held and how many of them were answered, the merges
// the fake was told of and their envelopes published, and the envelopes the stream acknowledged
// among those. A merge publishes two envelopes. Unacked counts each envelope the stream did not
// acknowledge: one it refused, one whose publish failed, one of a merge the fake could not be told
// of, which is not published and no merge of Merges, and one whose acknowledgement had not come
// within mergeAckWait of the last merge, or before the run ended. SettingsGiven says the delivery
// settings the merges named are those the load test gave the copy (loadgen delivery-settings'
// record, -merge-settings), which are not production's.
type mergesRecord struct {
	PerDay        float64 `json:"merges_per_day"`
	Seed          uint64  `json:"seed"`
	Repo          string  `json:"repo"`
	WorkflowPath  string  `json:"workflow_path"`
	SettingsGiven bool    `json:"settings_given,omitempty"`
	OpenHeads     int     `json:"open_heads"`
	Views         int     `json:"views"`
	ViewsAnswered int64   `json:"views_answered"`
	Merges        int     `json:"merges"`
	Copies        int     `json:"copies,omitempty"`
	Envelopes     int     `json:"envelopes"`
	Acked         int     `json:"acked"`
	Duplicates    int     `json:"duplicates"`
	Unacked       int     `json:"unacked"`
	FirstError    string  `json:"first_error,omitempty"`
}

// mergeArrivals are the arrival times of an open-loop Poisson process at perDay a day over
// [from, to): exponential gaps of mean 86,400/perDay s drawn from r.
func mergeArrivals(r *rand.Rand, perDay float64, from, to time.Time) []time.Time {
	if perDay <= 0 {
		return nil
	}
	mean := float64(24*time.Hour) / perDay
	var out []time.Time
	for at := from.Add(time.Duration(r.ExpFloat64() * mean)); at.Before(to); at = at.Add(time.Duration(r.ExpFloat64() * mean)) {
		out = append(out, at)
	}
	return out
}

// mergeMessage is one envelope of a merge: the subject it goes on, its Nats-Msg-Id and the
// envelope.
type mergeMessage struct {
	subject, msgID string
	envelope       contracts.Envelope
}

// mergeOf is one merge the driver publishes: the head it closes, its author, when, the n-th of its
// run, and the run's id (the window's start in Unix seconds), which keeps a delivery, a workflow
// run and a message id apart from another run's.
type mergeOf struct {
	head         prHead
	author       string
	workflowPath string
	at           time.Time
	n            int
	run          int64
}

// mergeEnvelopes are the two envelopes of m: the pull request closed as merged by its author, and
// the completed run of the deploy workflow on the default branch at the merge's commit.
func mergeEnvelopes(m mergeOf) []mergeMessage {
	owner, name, _ := strings.Cut(m.head.Repo, "/")
	repository := map[string]any{
		"full_name": m.head.Repo, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main",
	}
	at := m.at.UTC().Format(time.RFC3339)
	mergeSHA := githubfake.MergeCommitSHA(m.head.Repo, m.head.Number)
	id := fmt.Sprintf("loadgen-merge-%d-%d", m.run, m.n)
	pr := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: id + "-pr", EventID: id + "-pr", TraceID: id,
		Body: map[string]any{
			"action":     "closed",
			"repository": repository,
			"sender":     map[string]any{"login": m.author},
			"pull_request": map[string]any{
				"number":           m.head.Number,
				"title":            fmt.Sprintf("loadgen merge %d", m.n),
				"html_url":         fmt.Sprintf("https://github.com/%s/pull/%d", m.head.Repo, m.head.Number),
				"user":             map[string]any{"login": m.author},
				"state":            "closed",
				"merged":           true,
				"merge_commit_sha": mergeSHA,
				"merged_at":        at,
				"merged_by":        map[string]any{"login": m.author},
				"updated_at":       at,
				"draft":            false,
				"head":             map[string]any{"sha": m.head.SHA, "ref": fmt.Sprintf("loadgen-%d", m.head.Number), "repo": map[string]any{"full_name": m.head.Repo}},
				"base":             map[string]any{"ref": "main"},
			},
		},
	})
	runID := m.run*100_000 + int64(m.n)
	workflow := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{
		Event: "workflow_run", Delivery: id + "-workflow", EventID: id + "-workflow", TraceID: id,
		Body: map[string]any{
			"action":     "completed",
			"repository": repository,
			"sender":     map[string]any{"login": m.author},
			"workflow_run": map[string]any{
				"id":             runID,
				"run_attempt":    1,
				"name":           "deploy",
				"path":           m.workflowPath,
				"head_branch":    "main",
				"head_sha":       mergeSHA,
				"status":         "completed",
				"conclusion":     "success",
				"event":          "push",
				"run_started_at": at,
				"updated_at":     at,
				"html_url":       fmt.Sprintf("https://github.com/%s/actions/runs/%d", m.head.Repo, runID),
				"pull_requests":  []any{},
			},
		},
	})
	return []mergeMessage{
		{subject: pr.Topic, msgID: id + "-pr", envelope: pr},
		{subject: workflow.Topic, msgID: id + "-workflow", envelope: workflow},
	}
}

// told is what the driver tells the GitHub fake of m before it publishes m: its time in whole
// seconds, as its envelope names it and GitHub answers it.
func (m mergeOf) told() githubfake.Merge {
	return githubfake.Merge{Repository: m.head.Repo, Number: m.head.Number, Author: m.author, Labels: mergeLabels, MergedAt: m.at.UTC().Truncate(time.Second)}
}

// natsMsg is m as the driver publishes it: the envelope's JSON on its subject, under its
// Nats-Msg-Id, which the stream drops a repeat of.
func (m mergeMessage) natsMsg() (*nats.Msg, error) {
	data, err := json.Marshal(m.envelope)
	if err != nil {
		return nil, err
	}
	msg := &nats.Msg{Subject: m.subject, Data: data, Header: nats.Header{}}
	msg.Header.Set(nats.MsgIdHdr, m.msgID)
	return msg, nil
}

// mergesDriver publishes the merges of a run: at perDay a day from seed, closing heads in turn
// (a run with more merges than heads closes the first again), each by the next of authors in
// turn, with the deploy workflow at workflowPath. tell tells the GitHub fake of a merge, and
// publish sends one message and answers its acknowledgement's future. In the pre-window phase
// (copies above 0) each merge is published copies times at its arrival, copy k closing replica
// k's head of the same source head (replicas, aligned as webhookReplicas aligns them), each copy a
// merge of its own, with its own delivery, workflow run and message ids.
type mergesDriver struct {
	perDay        float64
	seed          uint64
	workflowPath  string
	settingsGiven bool
	heads         []prHead
	authors       []string
	tell          func(context.Context, githubfake.Merge) error
	copies        int
	replicas      [][]prHead
	publish       func(*nats.Msg) (nats.PubAckFuture, error)
	ackWait       time.Duration
}

// mergesOf are the merges of the n-th arrival at at: one in a window, each copy in the phase.
func (d *mergesDriver) mergesOf(n int, at time.Time, run int64) []mergeOf {
	if d.copies == 0 {
		return []mergeOf{{head: d.heads[n%len(d.heads)], author: d.authors[n%len(d.authors)], workflowPath: d.workflowPath, at: at, n: n, run: run}}
	}
	out := make([]mergeOf, d.copies)
	for k := range out {
		out[k] = mergeOf{head: d.replicas[k][n%len(d.replicas[0])], author: d.authors[n%len(d.authors)], workflowPath: d.workflowPath, at: at, n: n*d.copies + k, run: run}
	}
	return out
}

// run publishes the merges whose arrivals fall in [from, to), each once sleep has waited for its
// arrival and the fake has been told of it, and answers what it published and what the stream
// acknowledged. A sleep that ends early (the run's end) ends the publishing.
func (d *mergesDriver) run(ctx context.Context, from, to time.Time, sleep func(context.Context, time.Time) bool) mergesRecord {
	rec := mergesRecord{PerDay: d.perDay, Seed: d.seed, WorkflowPath: d.workflowPath, SettingsGiven: d.settingsGiven, OpenHeads: len(d.heads), Copies: d.copies}
	if len(d.heads) > 0 {
		rec.Repo = d.heads[0].Repo
	}
	fail := func(err error) {
		rec.Unacked++
		if rec.FirstError == "" {
			rec.FirstError = err.Error()
		}
	}
	var futures []nats.PubAckFuture
	for n, at := range mergeArrivals(rand.New(rand.NewPCG(d.seed, 0)), d.perDay, from, to) {
		if !sleep(ctx, at) {
			break
		}
		for _, merge := range d.mergesOf(n, at, from.Unix()) {
			envelopes := mergeEnvelopes(merge)
			if err := d.tell(ctx, merge.told()); err != nil {
				for range envelopes {
					rec.Envelopes++
					fail(err)
				}
				continue
			}
			rec.Merges++
			for _, m := range envelopes {
				rec.Envelopes++
				msg, err := m.natsMsg()
				if err != nil {
					fail(err)
					continue
				}
				future, err := d.publish(msg)
				if err != nil {
					fail(err)
					continue
				}
				futures = append(futures, future)
			}
		}
	}
	deadline := time.NewTimer(d.ackWait)
	defer deadline.Stop()
	var late error
	for _, f := range futures {
		if late != nil {
			select {
			case ack := <-f.Ok():
				rec.Acked++
				if ack.Duplicate {
					rec.Duplicates++
				}
			case err := <-f.Err():
				fail(err)
			default:
				fail(late)
			}
			continue
		}
		select {
		case ack := <-f.Ok():
			rec.Acked++
			if ack.Duplicate {
				rec.Duplicates++
			}
		case err := <-f.Err():
			fail(err)
		case <-deadline.C:
			late = fmt.Errorf("no acknowledgement within %s", d.ackWait)
			fail(late)
		case <-ctx.Done():
			late = fmt.Errorf("no acknowledgement before the run ended: %w", ctx.Err())
			fail(late)
		}
	}
	return rec
}

// readMergeHeads reads -merge-heads, seeded-heads.json of loadgen pr-heads, before the run
// connects to anything.
func readMergeHeads(path string) ([]prHead, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-merge-heads: %w", err)
	}
	var seeded seededHeads
	if err := json.Unmarshal(b, &seeded); err != nil {
		return nil, fmt.Errorf("-merge-heads %s is not seeded-heads.json: %w", path, err)
	}
	if len(seeded.Heads) == 0 {
		return nil, fmt.Errorf("-merge-heads %s lists no head", path)
	}
	return seeded.Heads, nil
}

// readMergeSettings reads -merge-settings, the record of loadgen delivery-settings, before the run
// connects to anything: whether the load test gave the copy the delivery settings the merges name.
func readMergeSettings(path string) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("-merge-settings: no record of loadgen delivery-settings: %w", err)
	}
	var rec deliverySettingsRecord
	if err := json.Unmarshal(b, &rec); err != nil || rec.At.IsZero() {
		return false, fmt.Errorf("-merge-settings %s is not a record of loadgen delivery-settings", path)
	}
	return rec.Given, nil
}

// openHeadsOf is the open heads of repo among heads, in their order: the ones the merges close.
func openHeadsOf(heads []prHead, repo string) []prHead {
	var open []prHead
	for _, h := range heads {
		if h.Repo == repo && h.State == "open" {
			open = append(open, h)
		}
	}
	return open
}

// deliverySettings is what the driver's merges and workflow runs name of the copy's delivery
// settings (GET /api/v1/settings/delivery): the deploy repository and workflow path, and the
// population's authors, whose merges intake completes.
type deliverySettings struct {
	DeployRepo         string   `json:"deploy_repo"`
	DeployWorkflowPath string   `json:"deploy_workflow_path"`
	PopulationAuthors  []string `json:"population_authors"`
}

// deliverySettingsOf reads the copy's delivery settings, and refuses settings with no deploy
// repository or workflow, whose merges mark no delivery view, or with no population author, whose
// merges intake skips before it reads them.
func deliverySettingsOf(ctx context.Context, a *api) (deliverySettings, error) {
	res := a.call(ctx, http.MethodGet, "/api/v1/settings/delivery", who{person: mergeActor}, nil)
	if res.err != nil {
		return deliverySettings{}, fmt.Errorf("read the delivery settings: %w", res.err)
	}
	if res.status != http.StatusOK {
		return deliverySettings{}, fmt.Errorf("read the delivery settings: HTTP %d %s", res.status, trunc(res.body))
	}
	var settings deliverySettings
	if err := json.Unmarshal(res.body, &settings); err != nil {
		return deliverySettings{}, fmt.Errorf("the delivery settings: %w", err)
	}
	switch {
	case settings.DeployRepo == "" || settings.DeployWorkflowPath == "":
		return deliverySettings{}, errors.New("the copy has no delivery settings, so no merge marks a delivery view")
	case len(settings.PopulationAuthors) == 0:
		return deliverySettings{}, errors.New("the copy's delivery settings name no population author, so intake would complete no merge")
	}
	return settings, nil
}

// deliveryViewFrame is the subscribe frame of the i-th delivery view: a timeline of the
// deploy repository over [start - mergeViewDays - i s, start + 1 day).
func deliveryViewFrame(i int, repo string, start time.Time) map[string]any {
	from := start.Add(-mergeViewDays*24*time.Hour - time.Duration(i)*time.Second).UTC().Format(time.RFC3339)
	to := start.Add(24 * time.Hour).UTC().Format(time.RFC3339)
	query := "repo=" + repo
	return map[string]any{"type": "subscribe", "sub": fmt.Sprintf("merges-%d", i), "view": dispatchlive.DeliveryLiveView{
		Kind: "timeline", Window: &dispatchlive.DeliveryLiveWindow{From: &from, To: &to}, Query: &query,
	}}
}

// deliveryViews are the delivery views a run holds open, and how many of them their snapshot
// answered.
type deliveryViews struct {
	answered atomic.Int64
	done     sync.WaitGroup
}

// openDeliveryViews holds n delivery views open on the live socket of dispatch until ctx ends, one
// socket each, as a viewer of its own (personHeader), and counts each view whose snapshot came. A
// socket that ends is opened again.
func openDeliveryViews(ctx context.Context, dispatch, repo string, n int, start time.Time) (*deliveryViews, error) {
	url, err := liveSocketURL(dispatch)
	if err != nil {
		return nil, err
	}
	v := &deliveryViews{}
	dialer := &websocket.Dialer{HandshakeTimeout: 10 * time.Second, EnableCompression: true}
	for i := range n {
		v.done.Go(func() {
			answered := false
			for ctx.Err() == nil {
				header, err := personHeader(ctx, dispatch, fmt.Sprintf("%s-%d", mergeActor, i))
				if err != nil {
					sleepUntil(ctx, time.Now().Add(time.Second))
					continue
				}
				conn, resp, err := dialer.DialContext(ctx, url, header)
				if resp != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
				if err != nil {
					sleepUntil(ctx, time.Now().Add(time.Second))
					continue
				}
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				if err := conn.WriteJSON(deliveryViewFrame(i, repo, start)); err == nil {
					for {
						var frame struct {
							Type string `json:"type"`
						}
						if err := conn.ReadJSON(&frame); err != nil {
							break
						}
						if frame.Type == "snapshot" && !answered {
							answered = true
							v.answered.Add(1)
						}
					}
				}
				stop()
				_ = conn.Close()
			}
		})
	}
	return v, nil
}

// jetStreamPublisher is the publish of a mergesDriver on the NATS at url, and the close of its
// connection.
func jetStreamPublisher(url string) (func(*nats.Msg) (nats.PubAckFuture, error), func(), error) {
	nc, err := nats.Connect(url, nats.Name("loadgen-merges"), nats.MaxReconnects(-1))
	if err != nil {
		return nil, nil, fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	js, err := nc.JetStream(nats.PublishAsyncMaxPending(1024))
	if err != nil {
		nc.Close()
		return nil, nil, fmt.Errorf("jetstream: %w", err)
	}
	return func(msg *nats.Msg) (nats.PubAckFuture, error) { return js.PublishMsgAsync(msg) }, nc.Close, nil
}

// mergesConfig is loadgen run's merges driver: its rate (0 for none), the seeded heads it closes,
// the delivery views the run holds while it publishes, and whether the load test gave the copy the
// delivery settings the merges name (-merge-settings).
type mergesConfig struct {
	perDay        float64
	headsPath     string
	heads         []prHead
	views         int
	settingsGiven bool
}

// mergesRun is a run's merges driver under way: its views, opened before the window so their
// snapshots are in before the first merge, on a context of their own that stop ends, and the
// record its publishing answers.
type mergesRun struct {
	driver   *mergesDriver
	views    *deliveryViews
	count    int
	record   chan mergesRecord
	endViews context.CancelFunc
	close    func()
}

// startMerges reads the copy's deploy repository, workflow and population authors, the open heads
// of that repository, connects to the stream and opens the run's delivery views: everything the
// publishing needs, refused before the window starts. Each merge is told to the GitHub fake the
// run names (-github-fake) before it is published.
func (st *step) startMerges(ctx context.Context, a *api) (*mergesRun, error) {
	cfg := st.cfg.merges
	settings, err := deliverySettingsOf(ctx, a)
	if err != nil {
		return nil, err
	}
	repo := settings.DeployRepo
	heads := openHeadsOf(cfg.heads, repo)
	if len(heads) == 0 {
		return nil, fmt.Errorf("-merge-heads %s holds no open head of %s, the deploy repository: the driver would have no pull request to merge", cfg.headsPath, repo)
	}
	publish, closeNATS, err := jetStreamPublisher(st.cfg.ep.nats)
	if err != nil {
		return nil, err
	}
	fake := st.cfg.githubFake
	tell := func(ctx context.Context, m githubfake.Merge) error {
		return githubfake.TellMerge(ctx, shortClient, fake, m)
	}
	driver := &mergesDriver{
		perDay: cfg.perDay, seed: uint64(st.cfg.rngSeed), workflowPath: settings.DeployWorkflowPath, settingsGiven: cfg.settingsGiven,
		heads: heads, authors: settings.PopulationAuthors, tell: tell, publish: publish, ackWait: mergeAckWait,
	}
	if st.mix != nil && st.mix.setup.opt.phaseCopies > 0 {
		copies := st.mix.setup.opt.phaseCopies
		if driver.replicas, err = webhookReplicas(heads, st.mix.setup.copy.projectSpans(), copies); err != nil {
			closeNATS()
			return nil, fmt.Errorf("-merge-heads %s: %w", cfg.headsPath, err)
		}
		driver.copies = copies
	}
	viewsCtx, endViews := context.WithCancel(ctx)
	views, err := openDeliveryViews(viewsCtx, st.cfg.ep.dispatch, repo, cfg.views, time.Now())
	if err != nil {
		endViews()
		closeNATS()
		return nil, err
	}
	st.lg.Printf("merges: %g a day of %s's %d open heads by %d population authors, deploy workflow %s, %d delivery views, %d copies of each", cfg.perDay, repo, len(heads), len(settings.PopulationAuthors), settings.DeployWorkflowPath, cfg.views, driver.copies)
	return &mergesRun{
		driver: driver,
		views:  views, count: cfg.views, record: make(chan mergesRecord, 1), endViews: endViews, close: closeNATS,
	}, nil
}

// publish publishes the merges of [from, to) on a goroutine of its own.
func (m *mergesRun) publish(ctx context.Context, from, to time.Time) {
	go func() { m.record <- m.driver.run(ctx, from, to, sleepUntil) }()
}

// finish waits for the publishing and writes merges.json, with the views the run held and those
// their snapshot answered, while the views are still open.
func (m *mergesRun) finish(out string, lg *log.Logger) {
	rec := <-m.record
	rec.Views, rec.ViewsAnswered = m.count, m.views.answered.Load()
	if rec.Unacked > 0 {
		lg.Printf("merges: %d of %d envelopes were not acknowledged: %s", rec.Unacked, rec.Envelopes, rec.FirstError)
	}
	writeJSONFile(filepath.Join(out, mergesFile), rec, 0o644, lg)
}

// stop closes the views and waits for them, and closes the stream's connection.
func (m *mergesRun) stop() {
	m.endViews()
	m.views.done.Wait()
	m.close()
}
