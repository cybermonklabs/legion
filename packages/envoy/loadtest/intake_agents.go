package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	intakeSendRetry   = 250 * time.Millisecond
	intakeSendLimit   = time.Minute
	intakeArrivalWait = 5 * time.Second
)

type agentSend struct {
	Key       string     `json:"key"`
	From      string     `json:"from"`
	To        string     `json:"to"`
	Sent      time.Time  `json:"sent"`
	Answered  *time.Time `json:"answered,omitempty"`
	Arrived   *time.Time `json:"arrived,omitempty"`
	Arrivals  int        `json:"arrivals"`
	Tries     int        `json:"tries"`
	LastError string     `json:"last_error,omitempty"`
}

type agentRepeat struct {
	Session string      `json:"session"`
	Topic   string      `json:"topic"`
	Event   string      `json:"event"`
	At      []time.Time `json:"at"`
}

type intakeAgentsRecord struct {
	Started         time.Time              `json:"started"`
	Ended           *time.Time             `json:"ended,omitempty"`
	Sessions        int                    `json:"sessions"`
	Heads           int                    `json:"heads"`
	HeartbeatErrors int64                  `json:"heartbeat_errors"`
	Delivery        sessionDeliverySummary `json:"delivery"`
	Events          int                    `json:"events"`
	Repeats         []agentRepeat          `json:"repeats"`
	Sends           []agentSend            `json:"sends"`
}

type agentSaw struct {
	session      int
	topic, event string
}

type intakeAgents struct {
	client   *listenerclient.Client
	sessions []prSubscriberRecord
	prefix   string

	mu    sync.Mutex
	saw   map[agentSaw][]time.Time
	sends []*agentSend
}

func newIntakeAgents(client *listenerclient.Client, heads, sessions int, run int64) *intakeAgents {
	a := &intakeAgents{client: client, sessions: make([]prSubscriberRecord, sessions), prefix: fmt.Sprintf("loadgen-send-%d-", run), saw: map[agentSaw][]time.Time{}}
	for i := range a.sessions {
		a.sessions[i].Session = fmt.Sprintf("ses-intake-%d-%04d", run, i)
	}
	for i, h := range madeHeads(heads) {
		s := &a.sessions[i%sessions]
		s.PullRequests = append(s.PullRequests, prSubscribed{Repo: h.Repo, Number: h.Number})
	}
	a.sessions[0].Topics = []string{contracts.SlackSubject(webhookSlackTeam, webhookSlackChannel, "message")}
	return a
}

func (a *intakeAgents) sendIn(data []byte) (int, bool) {
	_, rest, found := bytes.Cut(data, []byte(a.prefix))
	if !found {
		return 0, false
	}
	end := bytes.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(rest)
	}
	n, err := strconv.Atoi(string(rest[:end]))
	return n, err == nil
}

func (a *intakeAgents) taken(rec relayFrameRec, env contracts.Envelope, data []byte) {
	if rec.Duplicate {
		return
	}
	at := time.Unix(0, rec.Recv).UTC()
	a.mu.Lock()
	defer a.mu.Unlock()
	if n, ok := a.sendIn(data); ok {
		if n < len(a.sends) && a.sends[n].To == a.sessions[rec.Session].Session {
			s := a.sends[n]
			s.Arrivals++
			if s.Arrived == nil {
				s.Arrived = &at
			}
		}
		return
	}
	saw := agentSaw{session: rec.Session, topic: rec.Subject, event: cmp.Or(env.DedupeKey, env.EventID)}
	a.saw[saw] = append(a.saw[saw], at)
}

func (a *intakeAgents) send(ctx context.Context) {
	a.mu.Lock()
	n := len(a.sends)
	s := &agentSend{Key: a.prefix + strconv.Itoa(n), From: a.sessions[n%len(a.sessions)].Session, To: a.sessions[(n+1)%len(a.sessions)].Session, Sent: time.Now().UTC()}
	a.sends = append(a.sends, s)
	message := listenerwire.SendRequest{TargetSession: s.To}
	message.SourceSession, message.Message, message.DedupeKey = s.From, s.Key, s.Key
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, intakeSendLimit)
	defer cancel()
	for {
		_, err := a.client.Call(ctx, http.MethodPost, "/v1/messages/send", message, nil)
		at := time.Now().UTC()
		a.mu.Lock()
		s.Tries++
		if err == nil {
			s.Answered = &at
		} else {
			s.LastError = err.Error()
		}
		a.mu.Unlock()
		if err == nil || !sleepUntil(ctx, time.Now().Add(intakeSendRetry)) {
			return
		}
	}
}

func (a *intakeAgents) sendEvery(ctx context.Context, every time.Duration) {
	var wg sync.WaitGroup
	defer wg.Wait()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			wg.Go(func() { a.send(context.WithoutCancel(ctx)) })
		}
	}
}

func (a *intakeAgents) fill(rec *intakeAgentsRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec.Events, rec.Repeats, rec.Sends = len(a.saw), []agentRepeat{}, make([]agentSend, len(a.sends))
	for i, s := range a.sends {
		rec.Sends[i] = *s
	}
	for saw, at := range a.saw {
		if len(at) > 1 {
			rec.Repeats = append(rec.Repeats, agentRepeat{Session: a.sessions[saw.session].Session, Topic: saw.topic, Event: saw.event, At: at})
		}
	}
	slices.SortFunc(rec.Repeats, func(a, b agentRepeat) int {
		return cmp.Or(a.At[0].Compare(b.At[0]), strings.Compare(a.Session, b.Session), strings.Compare(a.Event, b.Event))
	})
}

func runIntakeAgents(args []string) error {
	fs := newCommandFlagSet("intake-agents", "-listener <url> -listener-token-file <path> -nats <url> -heads <n> -out <file>",
		"Registers sessions as agents have them beside the webhook intake's load. Each of the first -heads made-up pull requests\n"+
			"has one session that follows it, and the first session also follows the Slack channel of loadgen webhooks' events.\n"+
			"Every -send-every one session sends a message to the next one through the listener. A send that gets no 2xx is tried\n"+
			"again with the same key every "+intakeSendRetry.String()+" for "+intakeSendLimit.String()+", and its time runs from the first try.\n"+
			"It writes -out once every session is registered, and again with \"ended\" at SIGTERM, SIGINT or the end of -duration:\n"+
			"{\"started\",\"ended\",\"sessions\",\"heads\",\"heartbeat_errors\",\"delivery\",\"events\",\"repeats\":[{\"session\",\"topic\",\"event\",\"at\"}],\n"+
			"\"sends\":[{\"key\",\"from\",\"to\",\"sent\",\"answered\",\"arrived\",\"arrivals\",\"tries\",\"last_error\"}]}. events counts each event once for a\n"+
			"session and topic, and repeats names those that came in more than one message of the stream. The same message of the\n"+
			"stream delivered again counts in delivery.duplicates alone: a session's client drops it.")
	listenerURL := fs.String("listener", "", "the listener (required)")
	tokenFile := fs.String("listener-token-file", "", "file holding the listener's bearer (required)")
	natsURL := fs.String("nats", "", "the hub, on which each session takes its messages (required)")
	heads := fs.Int("heads", 0, "how many made-up pull requests are followed, loadgen webhooks' -made-heads (required)")
	sessions := fs.Int("sessions", 60, "how many sessions follow them")
	every := fs.Duration("send-every", time.Second, "the time between two sends; the listener bounds what one session sends a minute, so the sessions take turns")
	duration := fs.Duration("duration", 0, "how long the sessions stay; 0 holds them until SIGTERM or SIGINT")
	out := fs.String("out", "", "where the record is written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *listenerURL == "" || *tokenFile == "" || *natsURL == "" || *out == "":
		return errors.New("-listener, -listener-token-file, -nats and -out are required")
	case *sessions < 2 || *heads < *sessions:
		return errors.New("-sessions must be at least 2, and -heads at least -sessions")
	case *every <= 0 || *duration < 0:
		return errors.New("-send-every must be above 0 and -duration at least 0")
	}
	var token string
	if err := readCredentials(credentialFile{"-listener-token", "-listener-token-file", *tokenFile, &token}); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}
	client := newListenerClient(*listenerURL, token, &http.Client{Timeout: 10 * time.Second})
	agents := newIntakeAgents(client, *heads, *sessions, time.Now().Unix())
	subscribers, err := startPRSubscribers(ctx, *natsURL, client, agents.sessions, agents.taken)
	if err != nil {
		return err
	}
	defer subscribers.close()
	rec := intakeAgentsRecord{Started: time.Now().UTC(), Sessions: *sessions, Heads: *heads, Repeats: []agentRepeat{}, Sends: []agentSend{}}
	if err := writeIndentedJSON(*out, rec); err != nil {
		return err
	}
	lg := newLogger("intake-agents")
	lg.Printf("registered %d sessions that follow %d pull requests", *sessions, *heads)
	var beats sync.WaitGroup
	beats.Go(func() { subscribers.beat(ctx) })
	agents.sendEvery(ctx, *every)
	beats.Wait()
	time.Sleep(intakeArrivalWait)
	ended := time.Now().UTC()
	rec.Ended, rec.HeartbeatErrors, rec.Delivery = &ended, subscribers.reg.heartbeatErrs.Load(), subscribers.ns.relay.summary()
	agents.fill(&rec)
	if err := writeIndentedJSON(*out, rec); err != nil {
		return err
	}
	lg.Printf("ended: %d sends, %d events seen, %d of them more than once", len(rec.Sends), rec.Events, len(rec.Repeats))
	return nil
}
