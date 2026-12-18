package main

import (
	"context"
	"crypto/sha1"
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

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/natsconn"
)

// The merges driver of loadgen run (-merges-per-day). While the run's delivery views are open on
// GET /ws/live, it publishes the envelopes of one merge for each arrival of an open-loop Poisson
// process: a pull_request envelope that closes an open head of the copy as merged, and the
// completed run of the deploy workflow that DeliverySettings names, for the merge's commit. Each
// is built by the listener's normalizer (contracts.GithubEnvelope), so its payload's kind is pr or
// workflow as Dispatch's intake routes it, and published to the notification stream over
// JetStream on the subject the normalizer gives, under a Nats-Msg-Id of its own. Every merge is in
// the deploy repository, which every view's filter names, so each merge marks each view: the live
// hub's worst overlap. The run writes what it published and what the stream acknowledged to the
// step's merges.json, from which the judge reads hub.merges.unacked and the GitHub requests of
// each changed head.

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

// mergeActor is the GitHub login the driver's merges name, as author, merger and sender.
const mergeActor = "loadgen-merges"

// mergesRecord is merges.json: the rate, the deploy repository and workflow the merges named, the
// open heads they closed, the views the run held and how many of them were answered, the merges
// of the window, and the envelopes the stream acknowledged among those published. A merge
// publishes two envelopes. Unacked counts each envelope the stream did not acknowledge: one it
// refused, one whose publish failed, and one whose acknowledgement had not come within
// mergeAckWait.
type mergesRecord struct {
	PerDay        float64 `json:"merges_per_day"`
	Seed          uint64  `json:"seed"`
	Repo          string  `json:"repo"`
	WorkflowPath  string  `json:"workflow_path"`
	OpenHeads     int     `json:"open_heads"`
	Views         int     `json:"views"`
	ViewsAnswered int64   `json:"views_answered"`
	Merges        int     `json:"merges"`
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

// mergeOf is one merge the driver publishes: the head it closes, when, the n-th of its run, and the
// run's id (the window's start in Unix seconds), which keeps a delivery, a workflow run and a
// message id apart from another run's.
type mergeOf struct {
	head         prHead
	workflowPath string
	at           time.Time
	n            int
	run          int64
}

// mergeEnvelopes are the two envelopes of m: the pull request closed as merged, and the completed
// run of the deploy workflow on the default branch at the merge's commit.
func mergeEnvelopes(m mergeOf) []mergeMessage {
	owner, name, _ := strings.Cut(m.head.Repo, "/")
	repository := map[string]any{
		"full_name": m.head.Repo, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main",
	}
	at := m.at.UTC().Format(time.RFC3339)
	mergeSHA := mergeCommitSHA(m.head.Repo, m.head.Number)
	id := fmt.Sprintf("loadgen-merge-%d-%d", m.run, m.n)
	pr := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: id + "-pr", EventID: id + "-pr", TraceID: id,
		Body: map[string]any{
			"action":     "closed",
			"repository": repository,
			"sender":     map[string]any{"login": mergeActor},
			"pull_request": map[string]any{
				"number":           m.head.Number,
				"title":            fmt.Sprintf("loadgen merge %d", m.n),
				"html_url":         fmt.Sprintf("https://github.com/%s/pull/%d", m.head.Repo, m.head.Number),
				"user":             map[string]any{"login": mergeActor},
				"state":            "closed",
				"merged":           true,
				"merge_commit_sha": mergeSHA,
				"merged_at":        at,
				"merged_by":        map[string]any{"login": mergeActor},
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
			"sender":     map[string]any{"login": mergeActor},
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

// mergeCommitSHA is the merge commit of a head: the sha1 of its repository and number, a sha no
// head of the seed holds.
func mergeCommitSHA(repo string, number int) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("merge:%s#%d", repo, number))))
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
// (a run with more merges than heads closes the first again), with the deploy workflow at
// workflowPath. publish sends one message and answers its acknowledgement's future.
type mergesDriver struct {
	perDay       float64
	seed         uint64
	workflowPath string
	heads        []prHead
	publish      func(*nats.Msg) (nats.PubAckFuture, error)
	ackWait      time.Duration
}

// run publishes the merges whose arrivals fall in [from, to), each once sleep has waited for its
// arrival, and answers what it published and what the stream acknowledged. A sleep that ends
// early (the run's end) ends the publishing.
func (d *mergesDriver) run(ctx context.Context, from, to time.Time, sleep func(context.Context, time.Time) bool) mergesRecord {
	rec := mergesRecord{PerDay: d.perDay, Seed: d.seed, WorkflowPath: d.workflowPath, OpenHeads: len(d.heads)}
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
		rec.Merges++
		for _, m := range mergeEnvelopes(mergeOf{head: d.heads[n%len(d.heads)], workflowPath: d.workflowPath, at: at, n: n, run: from.Unix()}) {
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
	deadline := time.NewTimer(d.ackWait)
	defer deadline.Stop()
	for _, f := range futures {
		select {
		case ack := <-f.Ok():
			rec.Acked++
			if ack.Duplicate {
				rec.Duplicates++
			}
		case err := <-f.Err():
			fail(err)
		case <-deadline.C:
			fail(fmt.Errorf("no acknowledgement within %s", d.ackWait))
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

// deliverySettingsOf is the deploy repository and workflow path of the copy's delivery settings
// (GET /api/v1/settings/delivery), which the driver's merges and workflow runs name.
func deliverySettingsOf(ctx context.Context, a *api) (repo, workflowPath string, err error) {
	res := a.call(ctx, http.MethodGet, "/api/v1/settings/delivery", who{person: mergeActor}, nil)
	if res.err != nil {
		return "", "", fmt.Errorf("read the delivery settings: %w", res.err)
	}
	if res.status != http.StatusOK {
		return "", "", fmt.Errorf("read the delivery settings: HTTP %d %s", res.status, trunc(res.body))
	}
	var settings struct {
		DeployRepo         string `json:"deploy_repo"`
		DeployWorkflowPath string `json:"deploy_workflow_path"`
	}
	if err := json.Unmarshal(res.body, &settings); err != nil {
		return "", "", fmt.Errorf("the delivery settings: %w", err)
	}
	if settings.DeployRepo == "" || settings.DeployWorkflowPath == "" {
		return "", "", errors.New("the copy has no delivery settings, so no merge marks a delivery view")
	}
	return settings.DeployRepo, settings.DeployWorkflowPath, nil
}

// deliveryViewFrame is the subscribe frame of the i-th delivery view: a timeline of the
// deploy repository over [start - mergeViewDays - i s, start + 1 day).
func deliveryViewFrame(i int, repo string, start time.Time) map[string]any {
	from := start.Add(-mergeViewDays*24*time.Hour - time.Duration(i)*time.Second).UTC().Format(time.RFC3339)
	to := start.Add(24 * time.Hour).UTC().Format(time.RFC3339)
	query := "repo=" + repo
	return map[string]any{"type": "subscribe", "sub": fmt.Sprintf("merges-%d", i), "view": dispatchapi.DeliveryLiveView{
		Kind: "timeline", Window: &dispatchapi.DeliveryLiveWindow{From: &from, To: &to}, Query: &query,
	}}
}

// deliveryViews are the delivery views a run holds open, and how many of them their snapshot
// answered.
type deliveryViews struct {
	answered atomic.Int64
	done     sync.WaitGroup
}

// openDeliveryViews holds n delivery views open on the live socket of dispatch until ctx ends, one
// socket each, as a viewer named in the trusted identity header, and counts each view whose
// snapshot came. A socket that ends is opened again.
func openDeliveryViews(ctx context.Context, dispatch, repo string, n int, start time.Time) (*deliveryViews, error) {
	url, err := liveSocketURL(dispatch)
	if err != nil {
		return nil, err
	}
	v := &deliveryViews{}
	dialer := &websocket.Dialer{HandshakeTimeout: 10 * time.Second, EnableCompression: true}
	for i := range n {
		v.done.Go(func() {
			header := http.Header{"X-Dispatch-User": {fmt.Sprintf("%s-%d", mergeActor, i)}}
			answered := false
			for ctx.Err() == nil {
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
// and the delivery views the run holds while it publishes.
type mergesConfig struct {
	perDay    float64
	headsPath string
	heads     []prHead
	views     int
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

// startMerges reads the copy's deploy repository and workflow, the open heads of that
// repository, connects to the stream and opens the run's delivery views: everything the
// publishing needs, refused before the window starts.
func (st *step) startMerges(ctx context.Context, a *api) (*mergesRun, error) {
	cfg := st.cfg.merges
	repo, workflowPath, err := deliverySettingsOf(ctx, a)
	if err != nil {
		return nil, err
	}
	heads := openHeadsOf(cfg.heads, repo)
	if len(heads) == 0 {
		return nil, fmt.Errorf("-merge-heads %s holds no open head of %s, the deploy repository: the driver would have no pull request to merge", cfg.headsPath, repo)
	}
	publish, closeNATS, err := jetStreamPublisher(st.cfg.ep.nats)
	if err != nil {
		return nil, err
	}
	viewsCtx, endViews := context.WithCancel(ctx)
	views, err := openDeliveryViews(viewsCtx, st.cfg.ep.dispatch, repo, cfg.views, time.Now())
	if err != nil {
		endViews()
		closeNATS()
		return nil, err
	}
	st.lg.Printf("merges: %g a day of %s's %d open heads, deploy workflow %s, %d delivery views", cfg.perDay, repo, len(heads), workflowPath, cfg.views)
	return &mergesRun{
		driver: &mergesDriver{perDay: cfg.perDay, seed: uint64(st.cfg.rngSeed), workflowPath: workflowPath, heads: heads, publish: publish, ackWait: mergeAckWait},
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
