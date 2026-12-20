package main

// loadgen pr-subscribers holds the copy's subscriptions to pull request topics. The webhook
// listener owes a merge-state read only of a pull request a session subscribes to by its number
// (internal/mergestate), and the mix replay's sessions follow no topic, so this command registers
// sessions of its own: production's sessions and subscribed pull requests at the named day's peak
// (prSubscriptionsReading) times the multiple, on the pull request heads the copy holds
// (seeded-heads.json), slot j of each of replicas 0 to M-1 as the webhook sender places a
// delivery's copies (webhookReplicas). Each session takes its consumer's frames and beats as the
// plugin does (relay.go, sessions.go), so the subscriptions stand until the command is stopped.

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
	"github.com/sjawhar/envoy/natsconn"
)

// prSubscriptionsDefaultName is the committed reading pr-subscribers holds when -reading is
// empty; the binary carries it.
const prSubscriptionsDefaultName = "pr-subscriptions-2026-11-30.json"

//go:embed pr-subscriptions-2026-11-30.json
var prSubscriptionsDefault []byte

// prSubscriptionsReading is a day of production's subscriptions to pull request topics, from the
// listener's record (its rule and commands say how it was read): the peak of the pull requests
// live sessions subscribed to in one live window, with the sessions that held them, and the
// shares of the day's deliveries that owe a merge-state read, which the webhook sender sends at.
type prSubscriptionsReading struct {
	Day                 string             `json:"day"`
	From                time.Time          `json:"from"`
	To                  time.Time          `json:"to"`
	Source              string             `json:"source"`
	Rule                string             `json:"rule"`
	Commands            []string           `json:"commands"`
	Peak                prSubscriptionPeak `json:"peak"`
	MeanPullRequests    float64            `json:"mean_pull_requests"`
	DayPullRequests     int                `json:"day_pull_requests"`
	DaySessions         int                `json:"day_sessions"`
	Pushes              prReadingShare     `json:"pushes"`
	PullRequestTriggers prReadingShare     `json:"pull_request_triggers"`
}

// prSubscriptionPeak is the window of the day whose subscriptions named the most pull requests.
type prSubscriptionPeak struct {
	At           time.Time `json:"at"`
	PullRequests int       `json:"pull_requests"`
	Sessions     int       `json:"sessions"`
}

// prReadingShare is a kind of delivery of the day: how many there were, how many of them owed a
// merge-state read (a push to a base branch, or a pull_request delivery of a trigger action that
// named a subscribed pull request), and the rule that says which.
type prReadingShare struct {
	Deliveries int    `json:"deliveries"`
	Owing      int    `json:"owing"`
	Rule       string `json:"rule"`
}

func (s prReadingShare) share() float64 {
	if s.Deliveries == 0 {
		return 0
	}
	return float64(s.Owing) / float64(s.Deliveries)
}

// readPRSubscriptions reads path, or the committed reading for "", refusing one that names no
// peak, no session or no delivery of either kind.
func readPRSubscriptions(path string) (prSubscriptionsReading, string, error) {
	b, name := prSubscriptionsDefault, prSubscriptionsDefaultName+" (embedded)"
	if path != "" {
		var err error
		if b, err = os.ReadFile(path); err != nil {
			return prSubscriptionsReading{}, "", fmt.Errorf("-reading: %w", err)
		}
		name = path
	}
	var r prSubscriptionsReading
	if err := json.Unmarshal(b, &r); err != nil {
		return r, "", fmt.Errorf("-reading %s is no reading of subscribed pull requests: %w", name, err)
	}
	switch {
	case r.Peak.PullRequests < 1 || r.Peak.Sessions < 1 || r.Peak.Sessions > r.Peak.PullRequests:
		return r, "", fmt.Errorf("-reading %s names a peak of %d pull requests held by %d sessions: it needs one pull request at least, and no more sessions than pull requests", name, r.Peak.PullRequests, r.Peak.Sessions)
	case r.Pushes.Deliveries < 1 || r.PullRequestTriggers.Deliveries < 1 || r.Pushes.Owing > r.Pushes.Deliveries || r.PullRequestTriggers.Owing > r.PullRequestTriggers.Deliveries:
		return r, "", fmt.Errorf("-reading %s names no share of the day's push or pull_request deliveries", name)
	case r.Source == "" || r.Rule == "":
		return r, "", fmt.Errorf("-reading %s names no source or rule", name)
	}
	sum := sha256.Sum256(b)
	return r, name + " sha256:" + hex.EncodeToString(sum[:]), nil
}

// prSubscribersFile is where replay-mix's step keeps the command's record.
const prSubscribersFile = "pr-subscribers.json"

// prSubscribersRecord is pr-subscribers.json: the reading the subscriptions come from, the
// multiple, each session and the pull requests it subscribes, the shares the webhook sender sends
// at, and, once the command ends, how the sessions' beats and deliveries went. The judge takes the
// sessions it held to the window's end from the listener's live sessions (prSubscribersHeld).
type prSubscribersRecord struct {
	Reading          string                  `json:"reading"`
	Day              string                  `json:"day"`
	PeakAt           time.Time               `json:"peak_at"`
	PeakPullRequests int                     `json:"peak_pull_requests"`
	PeakSessions     int                     `json:"peak_sessions"`
	Multiple         int                     `json:"multiple"`
	PullRequests     int                     `json:"pull_requests"`
	BasePushShare    float64                 `json:"base_push_share"`
	TriggerShare     float64                 `json:"subscribed_trigger_share"`
	Sessions         []prSubscriberRecord    `json:"sessions"`
	Registered       time.Time               `json:"registered"`
	Ended            *time.Time              `json:"ended,omitempty"`
	HeartbeatErrors  int64                   `json:"heartbeat_errors"`
	Delivery         *sessionDeliverySummary `json:"delivery,omitempty"`
}

// prSubscriberRecord is one session: its id, the replica of its pull requests, and those pull
// requests.
type prSubscriberRecord struct {
	Session      string         `json:"session"`
	Replica      int            `json:"replica"`
	PullRequests []prSubscribed `json:"pull_requests"`
}

// prSubscribed is one subscribed pull request by its repository and number.
type prSubscribed struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

func (p prSubscribed) key() string { return p.Repo + "#" + strconv.Itoa(p.Number) }

// prSubscriberID is the copy's subscriber session i, apart from the mix replay's sessions
// (sessionID), so the replay's registrations neither take nor drop these sessions' topics.
func prSubscriberID(i int) string { return fmt.Sprintf("ses-prsub-%05d", i) }

// prSubscriptionTopics are the topics a session subscribes to for p, as production's sessions
// write them: the pull request's own topic and every topic under it, the merge-state topic among
// them (mergestate.NamesPullRequest reads the second).
func prSubscriptionTopics(p prSubscribed) []string {
	owner, repo, _ := strings.Cut(p.Repo, "/")
	pr := "pr." + strconv.Itoa(p.Number)
	return []string{contracts.GithubSubject(owner, repo, pr), contracts.GithubSubject(owner, repo, pr+".>")}
}

// planPRSubscribers places the reading's peak at multiple: its pull requests on as many slots of
// the copy's open heads (webhookReplicas), spread evenly over them, on each of replicas 0 to
// multiple-1, and its sessions times multiple, each replica's pull requests dealt in turn to that
// replica's sessions. A copy with fewer slots than the peak's pull requests is refused.
func planPRSubscribers(r prSubscriptionsReading, heads []prHead, spans map[string]int, multiple int) ([]prSubscriberRecord, error) {
	replicas, err := webhookReplicas(heads, spans, multiple)
	if err != nil {
		return nil, err
	}
	slots := len(replicas[0])
	if slots < r.Peak.PullRequests {
		return nil, fmt.Errorf("the copy's heads give %d open pull requests on each of replicas 0 to %d, fewer than the reading's %d subscribed at its peak", slots, multiple-1, r.Peak.PullRequests)
	}
	sessions := make([]prSubscriberRecord, 0, multiple*r.Peak.Sessions)
	for k := range multiple {
		for s := range r.Peak.Sessions {
			sessions = append(sessions, prSubscriberRecord{Session: prSubscriberID(k*r.Peak.Sessions + s), Replica: k})
		}
		for i := range r.Peak.PullRequests {
			h := replicas[k][i*slots/r.Peak.PullRequests]
			s := &sessions[k*r.Peak.Sessions+i%r.Peak.Sessions]
			s.PullRequests = append(s.PullRequests, prSubscribed{Repo: h.Repo, Number: h.Number})
		}
	}
	return sessions, nil
}

// readPRSubscribers reads the record -subscribed names.
func readPRSubscribers(path string) (prSubscribersRecord, error) {
	var rec prSubscribersRecord
	b, err := os.ReadFile(path)
	if err != nil {
		return rec, fmt.Errorf("-subscribed: %w", err)
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return rec, fmt.Errorf("-subscribed %s is not loadgen pr-subscribers' record: %w", path, err)
	}
	if rec.PullRequests == 0 {
		return rec, fmt.Errorf("-subscribed %s subscribes no pull request", path)
	}
	return rec, nil
}

// prSubscriberSessions are the subscriber sessions' registrations and NATS side.
type prSubscriberSessions struct {
	ns  *natsSessions
	reg *registrar
}

// startPRSubscribers subscribes each session's relay subject on one connection to natsURL and
// registers every session with the listener, 16 at a time, naming its pull requests' topics and
// asking for consumer delivery. Any session the listener refuses is an error naming how many.
func startPRSubscribers(ctx context.Context, natsURL string, listener *listenerclient.Client, sessions []prSubscriberRecord) (*prSubscriberSessions, error) {
	nc, err := nats.Connect(natsURL, nats.Name("loadgen-pr-subscribers"), nats.MaxReconnects(-1))
	if err != nil {
		return nil, fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	ns := &natsSessions{conns: []*nats.Conn{nc}, receipts: newCollector[receipt](1 << 10),
		envelopes: envelopeSamples{data: map[string][]byte{}, marked: map[string]bool{}}, relay: newRelaySessions(len(sessions), 1)}
	p := &prSubscriberSessions{ns: ns, reg: &registrar{listener: listener, bodies: make([]listenerwire.SubscribeRequest, len(sessions)), relay: ns.relay}}
	for i, s := range sessions {
		if _, err := nc.Subscribe(bus.DeliverSubject(s.Session), ns.relay.handler(ns, i, contracts.LegacyAgentSubject(s.Session), 0)); err != nil {
			p.close()
			return nil, err
		}
		var topics []string
		for _, pr := range s.PullRequests {
			topics = append(topics, prSubscriptionTopics(pr)...)
		}
		p.reg.bodies[i] = registrationFieldsOf(s.Session, topics, false)
	}
	if err := nc.Flush(); err != nil {
		p.close()
		return nil, err
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var refused []error
	sem := make(chan struct{}, 16)
	for i := range sessions {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := p.reg.register(ctx, i); err != nil {
				mu.Lock()
				refused = append(refused, fmt.Errorf("%s: %w", sessions[i].Session, err))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(refused) > 0 {
		p.close()
		return nil, fmt.Errorf("the listener took %d of %d subscriber sessions; the first refusal: %w", len(sessions)-len(refused), len(sessions), refused[0])
	}
	return p, nil
}

// beat registers one session again every contracts.SessionHeartbeat / sessions, in turn, so each
// session beats once a heartbeat, until ctx ends.
func (p *prSubscriberSessions) beat(ctx context.Context) {
	t := time.NewTicker(contracts.SessionHeartbeat / time.Duration(len(p.reg.bodies)))
	defer t.Stop()
	for i := 0; ; i = (i + 1) % len(p.reg.bodies) {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := p.reg.register(ctx, i); err != nil && ctx.Err() == nil {
				p.reg.heartbeatErrs.Add(1)
			}
		}
	}
}

func (p *prSubscriberSessions) close() {
	for _, nc := range p.ns.conns {
		nc.Close()
	}
}

func runPRSubscribers(args []string) error {
	fs := newCommandFlagSet("pr-subscribers", "", "")
	listenerURL := fs.String("listener", "", "the copy's listener, which each session registers with (required)")
	listenerTokenFile := fs.String("listener-token-file", "", "file holding the copy's listener bearer (required)")
	var listenerTokenGiven removedFlag
	listenerTokenGiven.register(fs, "listener-token", "-listener-token-file")
	natsURL := fs.String("nats", "", "the copy's NATS, on which each session takes its consumer's frames (required)")
	headsPath := fs.String("heads", "", "seeded-heads.json of loadgen pr-heads: the copy's pull request heads the sessions subscribe to (required)")
	copyPath := fs.String("copy", "", "the copy's copy.json, whose project spans place each head on its replica (required)")
	multiple := fs.Int("multiple", 0, "M: the reading's peak is subscribed on each of replicas 0 to M-1, as the pre-window phase's -phase-copies M sends a delivery to each; 0 is the copy's multiple")
	readingPath := fs.String("reading", "", "a reading of production's subscribed pull requests; empty is the binary's "+prSubscriptionsDefaultName)
	duration := fs.Duration("duration", 0, "how long the sessions stay; 0 holds them until SIGTERM or SIGINT")
	out := fs.String("out", "", "where the record is written, once every session is registered and again when the command ends (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen pr-subscribers -listener <url> -listener-token-file <path> -nats <url> -heads <seeded-heads.json> -copy <copy.json> [-multiple <m>] [-reading <file>] [-duration <d>] -out <file>")
		_, _ = fmt.Fprintln(fs.Output(), "Registers the copy's sessions subscribed to pull request topics, which the listener owes merge-state reads of:")
		_, _ = fmt.Fprintln(fs.Output(), "the reading's peak of subscribed pull requests and the sessions that held them, each times M, on the copy's open")
		_, _ = fmt.Fprintln(fs.Output(), "heads (slot j of each of replicas 0 to M-1), each session asking for consumer delivery, answering its frames")
		_, _ = fmt.Fprintln(fs.Output(), "and beating every 90 s until it is stopped. It writes, once every session is registered,")
		_, _ = fmt.Fprintln(fs.Output(), `{"reading","day","peak_at","peak_pull_requests","peak_sessions","multiple","pull_requests","base_push_share","subscribed_trigger_share","sessions":[{"session","replica","pull_requests":[{"repo","number"}]}],"registered"},`)
		_, _ = fmt.Fprintln(fs.Output(), `and adds "ended","heartbeat_errors" and "delivery" when it ends. loadgen webhooks -subscribed reads it. A session the listener refuses stops it.`)
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := listenerTokenGiven.refusal(); err != nil {
		return err
	}
	switch {
	case *listenerURL == "" || *listenerTokenFile == "":
		return errors.New("-listener and -listener-token-file are required: the copy's listener and its bearer")
	case *natsURL == "":
		return errors.New("-nats is required: the copy's NATS, on which each session takes its frames")
	case *headsPath == "" || *copyPath == "":
		return errors.New("-heads and -copy are required: the copy's heads and the replicas they are on")
	case *multiple < 0:
		return fmt.Errorf("-multiple must be at least 1, or 0 for the copy's multiple, not %d", *multiple)
	case *duration < 0:
		return fmt.Errorf("-duration must not be negative, not %s", *duration)
	case *out == "":
		return errors.New("-out is required: where the record is written")
	}
	var token string
	if err := readCredentials(credentialFile{"-listener-token", "-listener-token-file", *listenerTokenFile, &token}); err != nil {
		return err
	}
	reading, readingName, err := readPRSubscriptions(*readingPath)
	if err != nil {
		return err
	}
	heads, err := readMergeHeads(*headsPath)
	if err != nil {
		return err
	}
	copyRec, _, err := readCopyRecordPath(*copyPath)
	if err != nil {
		return err
	}
	m := *multiple
	if m == 0 {
		m = copyRec.Multiple
	}
	if m > copyRec.Multiple {
		return fmt.Errorf("-multiple %d is above the copy's multiple %d: replica k of each subscribed pull request is subscribed", m, copyRec.Multiple)
	}
	sessions, err := planPRSubscribers(reading, heads, copyRec.projectSpans(), m)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}
	listener := &listenerclient.Client{URL: *listenerURL, Token: token, HTTP: &http.Client{Timeout: 10 * time.Second}}
	subscribers, err := startPRSubscribers(ctx, *natsURL, listener, sessions)
	if err != nil {
		return err
	}
	defer subscribers.close()
	rec := prSubscribersRecord{Reading: readingName, Day: reading.Day, PeakAt: reading.Peak.At, PeakPullRequests: reading.Peak.PullRequests,
		PeakSessions: reading.Peak.Sessions, Multiple: m, PullRequests: m * reading.Peak.PullRequests,
		BasePushShare: reading.Pushes.share(), TriggerShare: reading.PullRequestTriggers.share(), Sessions: sessions, Registered: time.Now().UTC()}
	if dir := filepath.Dir(*out); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := writeIndentedJSON(*out, rec); err != nil {
		return err
	}
	lg := newLogger("pr-subscribers")
	lg.Printf("registered %d sessions subscribed to %d pull requests (%d at the peak of %s times %d), %s", len(sessions), rec.PullRequests, reading.Peak.PullRequests, reading.Day, m, *out)
	subscribers.beat(ctx)
	ended := time.Now().UTC()
	delivery := subscribers.ns.relay.summary()
	rec.Ended, rec.HeartbeatErrors, rec.Delivery = &ended, subscribers.reg.heartbeatErrs.Load(), &delivery
	if err := writeIndentedJSON(*out, rec); err != nil {
		return err
	}
	lg.Printf("ended: %d heartbeats refused, %d frames taken (%s)", rec.HeartbeatErrors, delivery.Frames, *out)
	return nil
}
