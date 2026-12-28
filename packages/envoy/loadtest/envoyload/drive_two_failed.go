package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/unansweredrelay"
)

const (
	failedRequestsDrive = "two_failed_requests"

	directReadWait     = 10 * time.Second
	leaderReadWait     = directReadWait / 2
	leaderReadDelay    = directReadWait * 3 / 4
	leaderReadLogged   = leaderReadWait + 5*time.Second
	failedRequestPoll  = 10 * time.Millisecond
	failedRequestTry   = 4*driveRequestWait + leaderReadDelay + leaderReadLogged
	failedRequestTries = 3

	requestUnanswered = "unanswered"
	requestRefused    = "refused"
	answeredInHTTP    = "http"
	answeredInLog     = "log"

	failedRequestsEvidence = "failed_requests_proxy"
	registryRoute          = "/v1/registry/"
	sessionsRoute          = "/v1/sessions/"

	leaderReadFailedLine = "session consumer kept: the session's record could not be read"
)

// FailedRequestReads are what two_failed_requests made: its two requests, how often it made them,
// and why each try before the last does not count.
type FailedRequestReads struct {
	Requests  []FailedRequest
	Tries     int
	Discarded []string
}

// FailedRequest is one of the two reads of a session's key that two_failed_requests has the drive's
// own listener make, each through the HTTP route Route. Subject is the NATS subject the listener
// sent the read on and Connection which of its connections carried it. SeenAt is when the drive's
// proxy read it off that connection, and RefusedAt when the proxy read NATS's refusal of it, nil for
// the read the proxy dropped (Outcome). EndedAt is when the listener stopped waiting for the read:
// the time of its answer for the refused one. For the one with no answer nothing shows that end, so
// it is worked out as directReadWait after SeenAt, and the drive refuses a build that sets another
// wait (BuildSpec.requestWaitSet).
//
// Status, Body and AnsweredAt are the route's HTTP answer. A route that answers 200 before it makes
// its read names no failure there: the read's answer is then the line LogLine that the listener
// logs, and AnswerFrom says which of the two is the answer. Names are the subjects whose refusal
// that answer names. AnsweredAfterRefusal says whether that answer came once NATS had refused the
// second read: an earlier answer can name no refusal at any build, so only a later one tells a build
// that hands one read's refusal to the other from a build that does not.
type FailedRequest struct {
	Route                string        `json:"route"`
	Subject              string        `json:"subject"`
	Connection           int           `json:"connection"`
	Outcome              string        `json:"outcome"`
	SeenAt               time.Time     `json:"seen_at"`
	RefusedAt            *time.Time    `json:"refused_at"`
	EndedAt              time.Time     `json:"ended_at"`
	Status               int           `json:"status"`
	Body                 string        `json:"body"`
	AnsweredAt           time.Time     `json:"answered_at"`
	AnswerFrom           string        `json:"answer_from"`
	LogLine              *DriveLogLine `json:"log_line"`
	Names                []string      `json:"names"`
	AnsweredAfterRefusal bool          `json:"answered_after_refusal"`
}

func (r FailedRequest) answer() string {
	if r.AnswerFrom == answeredInLog {
		if r.LogLine == nil {
			return ""
		}
		return r.LogLine.Attrs["error"]
	}
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(r.Body), &body) == nil {
		return body.Error
	}
	return r.Body
}

var deniedPublish = regexp.MustCompile(`Permissions Violation for Publish to "([^"]+)"`)

func deniedSubjects(text string) []string {
	subjects := []string{}
	for _, match := range deniedPublish.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(subjects, match[1]) {
			subjects = append(subjects, match[1])
		}
	}
	return subjects
}

func overlapIssue(unanswered, refused FailedRequest, wait time.Duration) string {
	after := refused.SeenAt.Sub(unanswered.SeenAt)
	switch {
	case unanswered.SeenAt.IsZero() || refused.SeenAt.IsZero() || refused.RefusedAt == nil:
		return "the proxy did not see both reads and the refusal"
	case unanswered.Connection != refused.Connection:
		return fmt.Sprintf("the listener sent its two reads on connections %d and %d, and keeps what NATS refused apart for each", unanswered.Connection, refused.Connection)
	case after <= wait/2:
		return fmt.Sprintf("the refused read was sent %s after the unanswered one, not over %s, so its own wait can end first", after, wait/2)
	case !refused.RefusedAt.Before(unanswered.SeenAt.Add(wait)) || !refused.RefusedAt.Before(unanswered.EndedAt):
		return fmt.Sprintf("NATS refused the second read at %s, after the first one's wait of %s from %s", refused.RefusedAt.Format(time.RFC3339Nano), wait, unanswered.SeenAt.Format(time.RFC3339Nano))
	}
	return ""
}

func failedRequestIssues(at string, d jvDrive, wait time.Duration) []string {
	var issues issueList
	requests, err := driveReadAs[[]FailedRequest](d, "requests")
	if err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	outcome := func(want string) int {
		return slices.IndexFunc(requests, func(r FailedRequest) bool { return r.Outcome == want })
	}
	i, j := outcome(requestUnanswered), outcome(requestRefused)
	if len(requests) != 2 || i < 0 || j < 0 {
		issues.addf("%s holds %d requests, not one that got no answer and one that NATS refused", at, len(requests))
		return issues
	}
	unanswered, refused := requests[i], requests[j]
	if unanswered.Subject == "" || refused.Subject == "" || unanswered.Subject == refused.Subject {
		issues.addf("%s's two requests are on %q and %q, not on two subjects", at, unanswered.Subject, refused.Subject)
	}
	if why := overlapIssue(unanswered, refused, wait); why != "" {
		issues.addf("%s's two requests did not fail at the same time: %s", at, why)
	}
	if text := unanswered.answer(); unanswered.Status < http.StatusBadRequest || text == "" {
		issues.addf("%s's unanswered request was answered %d %q, not with an error", at, unanswered.Status, text)
	}
	if text := refused.answer(); !slices.Equal(deniedSubjects(text), []string{refused.Subject}) {
		issues.addf("%s's refused request does not name the refusal of its own subject %s alone, in its %s answer: %d %q", at, refused.Subject, refused.AnswerFrom, refused.Status, text)
	}
	return issues
}

type relayedRead struct {
	connection int
	at         time.Time
	payload    []byte
}

type readWatch struct {
	direct, leader string

	mu      sync.Mutex
	dropped []relayedRead
	sent    []relayedRead
	refused []relayedRead
}

func (w *readWatch) see(op unansweredrelay.Operation) {
	read := relayedRead{connection: op.Connection, at: op.At.UTC(), payload: op.Payload}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case op.FromServer:
		if strings.HasPrefix(op.Line, "-ERR") && slices.Contains(deniedSubjects(op.Line), w.leader) {
			w.refused = append(w.refused, read)
		}
	case op.Subject == w.direct && op.Dropped:
		w.dropped = append(w.dropped, read)
	case op.Subject == w.leader:
		w.sent = append(w.sent, read)
	}
}

func (w *readWatch) directRead(since time.Time) (relayedRead, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := slices.IndexFunc(w.dropped, func(r relayedRead) bool { return !r.at.Before(since) })
	if i < 0 {
		return relayedRead{}, false
	}
	return w.dropped[i], true
}

func (w *readWatch) refusedRead(key string, since time.Time) (read, refusal relayedRead, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	places := map[int]int{}
	for _, sent := range w.sent {
		place := places[sent.connection]
		places[sent.connection]++
		if sent.at.Before(since) || !bytes.Contains(sent.payload, []byte(`"`+authKVKeys+bus.SessionBucket+"."+key+`"`)) {
			continue
		}
		for _, refused := range w.refused {
			if refused.connection != sent.connection {
				continue
			}
			if place == 0 {
				return sent, refused, true
			}
			place--
		}
		return sent, relayedRead{}, false
	}
	return relayedRead{}, relayedRead{}, false
}

func (w *readWatch) refusals(connection int, from, until time.Time) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, refused := range w.refused {
		if refused.connection == connection && !refused.at.Before(from) && !refused.at.After(until) {
			n++
		}
	}
	return n
}

type failedReads struct {
	w          *loadWorkload
	e          *EventContext
	wait       time.Duration
	watch      *readWatch
	listener   *ProcessSpool
	address    string
	unanswered string
	refused    string
}

func (w *loadWorkload) twoFailedRequests(ctx context.Context, e *EventContext) (reads FailedRequestReads, err error) {
	name := w.driveMark("two-failed")
	user, err := NewWebhookListenerGenerationUser(name, name, w.secret)
	if err != nil {
		return reads, err
	}
	user.Measured = false
	next := w.auth.clone()
	next.Users = append(next.Users, user)
	if next, err = RefuseSessionLeaderRead(next, user.Name); err != nil {
		return reads, err
	}
	if err := w.applyAuth(ctx, e, next); err != nil {
		return reads, fmt.Errorf("add user %s: %w", user.Name, err)
	}
	defer func() {
		without, revokeErr := RevokeUser(w.auth, user.Name)
		if revokeErr == nil {
			revokeErr = w.applyAuth(ctx, e, without)
		}
		err = errors.Join(err, revokeErr)
	}()

	r := &failedReads{w: w, e: e, wait: cmp.Or(w.opts.DirectReadWait, directReadWait),
		unanswered: w.driveMark("unanswered-read"), refused: w.driveMark("refused-read")}
	r.watch = &readWatch{direct: directReadSubject(r.unanswered), leader: SessionLeaderReadSubjects()[0]}
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return reads, fmt.Errorf("listen for the drive's proxy: %w", err)
	}
	relay, err := unansweredrelay.Start(socket, w.natsURL(w.opts.Servers[0], user.Name), r.watch.direct, unansweredrelay.Options{Watch: r.watch.see})
	if err != nil {
		return reads, errors.Join(err, socket.Close())
	}
	defer func() { err = errors.Join(err, relay.Close()) }()
	relay.Arm(math.MaxInt)
	r.listener, r.address, err = w.startDriveProgram(ctx, failedRequestsDrive, programListener,
		RunGeneration{InstanceID: name, InboxPrefix: defaultInboxPrefix, NATSUser: user.Name},
		map[string]string{"NATS_URLS": relay.URL(), "ENVOY_NATS_URLS": relay.URL()})
	if r.listener != nil {
		defer func() {
			err = errors.Join(err, w.stopDriveProgram(ctx, r.listener))
			durable := bus.ListenerDurable(name)
			if gone := w.js.DeleteConsumer(ctx, bus.Stream, durable); !errors.Is(gone, jetstream.ErrConsumerNotFound) {
				err = errors.Join(err, namedRequest("delete durable "+durable, gone))
			}
		}()
	}
	if err != nil {
		return reads, fmt.Errorf("start the drive's listener: %w", err)
	}
	for reads.Tries < failedRequestTries {
		reads.Tries++
		var why string
		if reads.Requests, why, err = r.try(ctx); err != nil || why == "" {
			return reads, err
		}
		reads.Discarded = append(reads.Discarded, why)
	}
	return reads, fmt.Errorf("none of %d tries made the event: %s", reads.Tries, strings.Join(reads.Discarded, "; "))
}

func directReadSubject(session string) string {
	stream := authKVStream + bus.SessionBucket
	return authJSAPI + "DIRECT.GET." + stream + "." + authKVKeys + bus.SessionBucket + "." + session
}

func (r *failedReads) try(ctx context.Context) (requests []FailedRequest, why string, err error) {
	began := time.Now()
	type answered struct {
		request FailedRequest
		err     error
	}
	first := make(chan answered, 1)
	go func() {
		request, err := r.ask(ctx, http.MethodGet, registryRoute+r.unanswered)
		first <- answered{request, err}
	}()
	var direct relayedRead
	if err := r.await(ctx, driveRequestWait, "the listener sent no direct read of the session's key", func() (ok bool, err error) {
		direct, ok = r.watch.directRead(began)
		return ok, nil
	}); err != nil {
		return nil, "", err
	}
	if err := r.e.sleep(ctx, time.Until(direct.at.Add(r.wait*3/4))); err != nil {
		return nil, "", err
	}
	refused, err := r.ask(ctx, http.MethodDelete, sessionsRoute+r.refused)
	if err != nil {
		return nil, "", err
	}
	var leader, refusal relayedRead
	if err := r.await(ctx, driveRequestWait, "NATS refused the listener no read of the session's key from the leader", func() (ok bool, err error) {
		leader, refusal, ok = r.watch.refusedRead(r.refused, direct.at)
		return ok, nil
	}); err != nil {
		return nil, "", err
	}
	refused.Subject, refused.Connection, refused.Outcome = r.watch.leader, leader.connection, requestRefused
	refused.SeenAt, refused.RefusedAt, refused.EndedAt = leader.at, &refusal.at, refused.AnsweredAt
	if refused.Status == http.StatusOK {
		line, at, err := r.logged(ctx, leader.at)
		if err != nil {
			return nil, "", err
		}
		refused.AnswerFrom, refused.LogLine, refused.EndedAt = answeredInLog, &line, at
	}
	refused.Names = deniedSubjects(refused.answer())

	got := <-first
	if got.err != nil {
		return nil, "", got.err
	}
	unanswered := got.request
	unanswered.Subject, unanswered.Connection, unanswered.Outcome = r.watch.direct, direct.connection, requestUnanswered
	unanswered.SeenAt, unanswered.EndedAt = direct.at, direct.at.Add(r.wait)
	unanswered.Names = deniedSubjects(unanswered.answer())
	if err := workloadSleep(ctx, time.Until(unanswered.EndedAt)); err != nil {
		return nil, "", err
	}
	until := unanswered.EndedAt
	if refused.EndedAt.After(until) {
		until = refused.EndedAt
	}
	if others := r.watch.refusals(leader.connection, direct.at, until) - 1; others > 0 {
		why = fmt.Sprintf("NATS refused other reads of %s on the same connection beside the two: %d", r.watch.leader, others)
	}
	unanswered.AnsweredAfterRefusal = !unanswered.AnsweredAt.Before(refusal.at)
	refused.AnsweredAfterRefusal = !refused.EndedAt.Before(refusal.at)
	return []FailedRequest{unanswered, refused}, cmp.Or(overlapIssue(unanswered, refused, r.wait), why), nil
}

func (r *failedReads) ask(ctx context.Context, method, route string) (FailedRequest, error) {
	request := FailedRequest{Route: method + " " + route, AnswerFrom: answeredInHTTP}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+r.address+route, nil)
	if err != nil {
		return request, err
	}
	setWorkloadIdentity(req.Header, route, r.w.apiToken)
	response, err := r.w.opts.HTTP.Do(req)
	if err != nil {
		return request, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	request.Status, request.Body, request.AnsweredAt = response.StatusCode, string(body), time.Now().UTC()
	return request, err
}

func (r *failedReads) logged(ctx context.Context, since time.Time) (line DriveLogLine, at time.Time, err error) {
	reader, ok := r.w.oc.Recorder.Store.(ObjectReader)
	if !ok {
		return line, at, errors.New("the attempt's store reads nothing back")
	}
	lines := driveLogLines{log: r.listener.InstanceID, own: func(l DriveLogLine) bool {
		return l.Msg == leaderReadFailedLine && l.Attrs["session_id"] == r.refused
	}}
	err = r.await(ctx, leaderReadLogged, "the listener logged no answer to its refused read", func() (bool, error) {
		data, err := r.listener.Snapshot(ctx, reader)
		if err != nil {
			return false, err
		}
		for _, l := range lines.read(data) {
			if at, err = l.at(); err != nil {
				return false, err
			}
			if !at.Before(since) {
				line, at = l.cut(), at.UTC()
				return true, nil
			}
		}
		return false, nil
	})
	return line, at, err
}

func (r *failedReads) await(ctx context.Context, bound time.Duration, what string, done func() (bool, error)) error {
	deadline := time.Now().Add(bound)
	for {
		if ok, err := done(); err != nil || ok {
			return err
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%s within %s", what, bound)
		}
		if err := workloadSleep(ctx, failedRequestPoll); err != nil {
			return err
		}
	}
}
