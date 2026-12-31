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

const mergesFile = "merges.json"

const mergesPerDayTenfold = 1450

const mergeViewsPerMultiple = 20

const mergeViewDays = 7

const mergeAckWait = time.Minute

const mergeActor = "loadgen-merges"

var mergeLabels = []string{"non-task"}

type mergesRecord struct {
	PerDay        float64             `json:"merges_per_day"`
	Seed          uint64              `json:"seed"`
	Repo          string              `json:"repo"`
	WorkflowPath  string              `json:"workflow_path"`
	SettingsGiven bool                `json:"settings_given,omitempty"`
	OpenHeads     int                 `json:"open_heads"`
	Views         int                 `json:"views"`
	ViewsAnswered int64               `json:"views_answered"`
	Merges        int                 `json:"merges"`
	MadeUpIDs     int                 `json:"made_up_ids"`
	Copies        int                 `json:"copies,omitempty"`
	Envelopes     int                 `json:"envelopes"`
	Acked         int                 `json:"acked"`
	Duplicates    int                 `json:"duplicates"`
	Unacked       int                 `json:"unacked"`
	FirstError    string              `json:"first_error,omitempty"`
	LastSent      *time.Time          `json:"last_sent,omitempty"`
	PhaseReceipts *phaseReceiptLedger `json:"phase_receipts,omitempty"`
}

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

type mergeMessage struct {
	subject, msgID string
	envelope       contracts.Envelope
}

type mergeOf struct {
	head         prHead
	author       string
	workflowPath string
	at           time.Time
	n            int
	run          int64
}

func mergeEnvelopes(m mergeOf) []mergeMessage {
	owner, name, _ := strings.Cut(m.head.Repo, "/")
	repository := map[string]any{
		"full_name": m.head.Repo, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main",
	}
	at := m.at.UTC().Format(time.RFC3339)
	mergeSHA := githubfake.MergeCommitSHA(m.head.Repo, m.head.Number)
	id := fmt.Sprintf("loadgen-merge-%d-%d", m.run, m.n)
	repositoryID, pullRequestID, title := m.head.identity()
	pr := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: id + "-pr", EventID: id + "-pr", TraceID: id,
		Body: map[string]any{
			"action":     "closed",
			"repository": repository,
			"sender":     map[string]any{"login": m.author},
			"pull_request": map[string]any{
				"id":               pullRequestID,
				"number":           m.head.Number,
				"title":            title,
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
				"base":             map[string]any{"ref": "main", "repo": map[string]any{"id": repositoryID, "full_name": m.head.Repo}},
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

func (m mergeOf) told() githubfake.Merge {
	return githubfake.Merge{Repository: m.head.Repo, Number: m.head.Number, Author: m.author, Labels: mergeLabels, MergedAt: m.at.UTC().Truncate(time.Second)}
}

func (m mergeMessage) natsMsg() (*nats.Msg, error) {
	data, err := json.Marshal(m.envelope)
	if err != nil {
		return nil, err
	}
	msg := &nats.Msg{Subject: m.subject, Data: data, Header: nats.Header{}}
	msg.Header.Set(nats.MsgIdHdr, m.msgID)
	return msg, nil
}

type mergesDriver struct {
	perDay        float64
	seed          uint64
	workflowPath  string
	settingsGiven bool
	heads         []prHead
	authors       []string
	tell          func(context.Context, githubfake.Merge) error
	lastSent      func() *time.Time
	copies        int
	replicas      [][]prHead
	publish       func(*nats.Msg) (nats.PubAckFuture, error)
	ackWait       time.Duration
	receipts      *phaseReceiptCollector
}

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

// announce publishes one merge before the warm-up. Dispatch keeps GitHub's answer that no pull
// request heads a commit for days once a pull request event has reached it, and for five minutes
// before that (delivery.PullRequestEventsArrive), so with the window's merges alone it would ask
// again in the window about commits that the warm-up asked about. The merge is of the last open
// head, which the window's merges reach last. merges.json leaves it out, since the judge divides
// the window's GitHub requests by the merges counted there.
func (d *mergesDriver) announce(ctx context.Context, at time.Time) error {
	merge := d.mergesOf(len(d.heads)-1, at, at.Unix())[0]
	if err := d.tell(ctx, merge.told()); err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, d.ackWait)
	defer cancel()
	for _, m := range mergeEnvelopes(merge) {
		msg, err := m.natsMsg()
		if err != nil {
			return err
		}
		future, err := d.publish(msg)
		if err != nil {
			return err
		}
		select {
		case <-future.Ok():
		case err := <-future.Err():
			return err
		case <-wait.Done():
			return fmt.Errorf("no acknowledgement of %s: %w", m.msgID, wait.Err())
		}
	}
	return nil
}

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
	type pendingPublication struct {
		future  nats.PubAckFuture
		receipt uint64
	}
	var futures []pendingPublication
	finishReceipt := func(id uint64, err error) {
		if id == 0 {
			return
		}
		if err == nil {
			err = errors.New("consumer not observed")
		}
		d.receipts.finish(id, time.Now().UTC(), err)
	}
	for n, at := range mergeArrivals(rand.New(rand.NewPCG(d.seed, 0)), d.perDay, from, to) {
		if !sleep(ctx, at) {
			break
		}
		merges := d.mergesOf(n, at, from.Unix())
		type notification struct {
			merge mergeOf
			err   error
		}
		completed := make(chan notification, len(merges))
		if len(merges) == 1 {
			completed <- notification{merge: merges[0], err: d.tell(ctx, merges[0].told())}
		} else {
			for _, merge := range merges {
				go func() {
					completed <- notification{merge: merge, err: d.tell(ctx, merge.told())}
				}()
			}
		}
		for range merges {
			told := <-completed
			envelopes := mergeEnvelopes(told.merge)
			if told.err != nil {
				for range envelopes {
					rec.Envelopes++
					fail(told.err)
				}
				continue
			}
			rec.Merges++
			if told.merge.head.PullRequestID == 0 {
				rec.MadeUpIDs++
			}
			for _, m := range envelopes {
				rec.Envelopes++
				msg, err := m.natsMsg()
				if err != nil {
					fail(err)
					continue
				}
				var receiptID uint64
				if d.receipts != nil {
					receiptID = d.receipts.begin("merges", "nats", "", m.msgID, time.Now().UTC())
				}
				future, err := d.publish(msg)
				if err != nil {
					finishReceipt(receiptID, err)
					fail(err)
					continue
				}
				futures = append(futures, pendingPublication{future: future, receipt: receiptID})
			}
		}
	}
	deadline := time.NewTimer(d.ackWait)
	defer deadline.Stop()
	var late error
	for _, pending := range futures {
		f := pending.future
		var receiptErr error
		if late != nil {
			select {
			case ack := <-f.Ok():
				rec.Acked++
				if ack.Duplicate {
					rec.Duplicates++
				}
			case err := <-f.Err():
				fail(err)
				receiptErr = err
			default:
				fail(late)
				receiptErr = late
			}
			finishReceipt(pending.receipt, receiptErr)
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
			receiptErr = err
		case <-deadline.C:
			late = fmt.Errorf("no acknowledgement within %s", d.ackWait)
			fail(late)
			receiptErr = late
		case <-ctx.Done():
			late = fmt.Errorf("no acknowledgement before the run ended: %w", ctx.Err())
			fail(late)
			receiptErr = late
		}
		finishReceipt(pending.receipt, receiptErr)
	}
	if d.lastSent != nil {
		rec.LastSent = d.lastSent()
	}
	if d.receipts != nil {
		ledger := d.receipts.snapshot()
		rec.PhaseReceipts = &ledger
	}
	return rec
}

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

func openHeadsOf(heads []prHead, repo string) []prHead {
	var open []prHead
	for _, h := range heads {
		if h.Repo == repo && h.State == "open" {
			open = append(open, h)
		}
	}
	return open
}

type deliverySettings struct {
	DeployRepo         string   `json:"deploy_repo"`
	DeployWorkflowPath string   `json:"deploy_workflow_path"`
	PopulationAuthors  []string `json:"population_authors"`
}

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

func deliveryViewFrame(i int, repo string, start time.Time) map[string]any {
	from := start.Add(-mergeViewDays*24*time.Hour - time.Duration(i)*time.Second).UTC().Format(time.RFC3339)
	to := start.Add(24 * time.Hour).UTC().Format(time.RFC3339)
	query := "repo=" + repo
	return map[string]any{"type": "subscribe", "sub": fmt.Sprintf("merges-%d", i), "view": dispatchlive.DeliveryLiveView{
		Kind: "timeline", Window: &dispatchlive.DeliveryLiveWindow{From: &from, To: &to}, Query: &query,
	}}
}

type deliveryViews struct {
	answered atomic.Int64
	done     sync.WaitGroup
}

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

func jetStreamPublisher(url string, options ...nats.Option) (func(*nats.Msg) (nats.PubAckFuture, error), func() *time.Time, func(), error) {
	trace := &publicationTrace{}
	opts, err := publicationOptions(url, trace, append([]nats.Option{nats.Name("loadgen-merges"), nats.MaxReconnects(-1)}, options...))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("nats options: %w", natsconn.ConnectionError(err))
	}
	nc, err := opts.Connect()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	js, err := nc.JetStream(nats.PublishAsyncMaxPending(1024))
	if err != nil {
		nc.Close()
		return nil, nil, nil, fmt.Errorf("jetstream: %w", err)
	}
	return func(msg *nats.Msg) (nats.PubAckFuture, error) { return js.PublishMsgAsync(msg) }, trace.lastSent, nc.Close, nil
}

type mergesConfig struct {
	perDay        float64
	headsPath     string
	heads         []prHead
	views         int
	settingsGiven bool
}

type mergesRun struct {
	driver      *mergesDriver
	views       *deliveryViews
	count       int
	record      chan mergesRecord
	endViews    context.CancelFunc
	close       func()
	tailReceipt uint64
}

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
	var receipts *phaseReceiptCollector
	var tailReceipt uint64
	if st.mix != nil && st.mix.setup.opt.phaseCopies > 0 {
		receipts = newPhaseReceiptCollector("run")
		tailReceipt = receipts.begin("merges", "nats", "", "publisher-tail", time.Now().UTC())
	}
	publish, lastSent, closeNATS, err := jetStreamPublisher(st.cfg.ep.nats)
	if err != nil {
		return nil, err
	}
	fake := st.cfg.githubFake
	tell := func(ctx context.Context, m githubfake.Merge) error {
		return githubfake.TellMerge(ctx, shortClient, fake, m)
	}
	driver := &mergesDriver{
		perDay: cfg.perDay, seed: uint64(st.cfg.rngSeed), workflowPath: settings.DeployWorkflowPath, settingsGiven: cfg.settingsGiven,
		heads: heads, authors: settings.PopulationAuthors, tell: tell, publish: publish, lastSent: lastSent, ackWait: mergeAckWait, receipts: receipts,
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
	run := &mergesRun{
		driver: driver,
		views:  views, count: cfg.views, record: make(chan mergesRecord, 1), endViews: endViews, close: closeNATS, tailReceipt: tailReceipt,
	}
	if driver.copies == 0 {
		if err := driver.announce(ctx, time.Now()); err != nil {
			run.stop()
			return nil, fmt.Errorf("the merge before the warm-up: %w", err)
		}
	}
	return run, nil
}

func (m *mergesRun) publish(ctx context.Context, from, to time.Time) {
	go func() { m.record <- m.driver.run(ctx, from, to, sleepUntil) }()
}

func (m *mergesRun) finish(out string, lg *log.Logger) {
	rec := <-m.record
	m.close()
	if m.driver.receipts != nil {
		if m.tailReceipt != 0 {
			m.driver.receipts.finish(m.tailReceipt, time.Now().UTC(), errors.New("consumer not observed"))
		}
		ledger := m.driver.receipts.snapshot()
		rec.PhaseReceipts = &ledger
	}
	if m.driver.lastSent != nil {
		rec.LastSent = m.driver.lastSent()
	}
	rec.Views, rec.ViewsAnswered = m.count, m.views.answered.Load()
	if rec.Unacked > 0 {
		lg.Printf("merges: %d of %d envelopes were not acknowledged: %s", rec.Unacked, rec.Envelopes, rec.FirstError)
	}
	writeJSONFile(filepath.Join(out, mergesFile), rec, 0o644, lg)
}

func (m *mergesRun) stop() {
	m.endViews()
	m.views.done.Wait()
	m.close()
}
