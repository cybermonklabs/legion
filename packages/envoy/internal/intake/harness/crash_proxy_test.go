//go:build intake_harness && unix

package harness

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// crashFenceCapture holds one wire-observed reclaim fence request and its
// committed server publish acknowledgement.
type crashFenceCapture struct {
	Kind                string    `json:"kind"`
	Subject             string    `json:"subject"`
	ExpectedStream      string    `json:"expected_stream"`
	ExpectedLastSubjSeq string    `json:"expected_last_subj_seq"`
	GuardedSubject      string    `json:"guarded_subject"`
	AckStream           string    `json:"ack_stream"`
	AckSequence         uint64    `json:"ack_sequence"`
	Duplicate           bool      `json:"duplicate"`
	ObservedAt          time.Time `json:"observed_at"`
}

// crashReclaimPass records one observed processor body-reclaim pass from its
// OBJ_envoy_intake_bodies listing request through the subsequent
// OBJ_envoy_intake_ci_pending_bodies pass start in runReclaim.
type crashReclaimPass struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
}

// crashWireObserver composes passive fence and reclaim-pass observation with
// temporary kill-point barriers over a single proctest.WireProxy.
type crashWireObserver struct {
	proxy *proctest.WireProxy

	mu                 sync.Mutex
	activeBefore       func(*nats.Msg) bool
	activeAfter        func(*nats.Msg, []byte)
	fences             []crashFenceCapture
	reclaimPasses      []crashReclaimPass
	activeReclaimStart time.Time
	reclaimNotify      chan struct{}
}

func crashStartWireObserver(t testing.TB, targetURL string) *crashWireObserver {
	t.Helper()
	obs := &crashWireObserver{
		proxy:         proctest.StartWireProxy(t, targetURL),
		reclaimNotify: make(chan struct{}, 1),
	}
	bodiesGet := "$JS.API.STREAM.MSG.GET.OBJ_" + bus.IntakeBodiesBucket
	bodiesMetaFilter := "$O." + bus.IntakeBodiesBucket + ".M.>"
	pendingGet := "$JS.API.STREAM.MSG.GET.OBJ_" + bus.IntakeCIPendingBodiesBucket
	pendingMetaFilter := "$O." + bus.IntakeCIPendingBodiesBucket + ".M.>"
	heldFenceSubject := "$KV." + bus.IntakeHeldBucket + "." + bus.IntakeHeldFenceKey

	obs.proxy.Set(func(msg *nats.Msg) bool {
		var request struct {
			LastBySubject string `json:"last_by_subj"`
		}
		if msg.Subject == bodiesGet && json.Unmarshal(msg.Data, &request) == nil && request.LastBySubject == bodiesMetaFilter {
			obs.mu.Lock()
			obs.activeReclaimStart = time.Now().UTC()
			obs.mu.Unlock()
		} else if msg.Subject == pendingGet && json.Unmarshal(msg.Data, &request) == nil && request.LastBySubject == pendingMetaFilter {
			now := time.Now().UTC()
			obs.mu.Lock()
			if !obs.activeReclaimStart.IsZero() {
				obs.reclaimPasses = append(obs.reclaimPasses, crashReclaimPass{
					StartedAt:  obs.activeReclaimStart,
					FinishedAt: now,
				})
				obs.activeReclaimStart = time.Time{}
				select {
				case obs.reclaimNotify <- struct{}{}:
				default:
				}
			}
			obs.mu.Unlock()
		}
		obs.mu.Lock()
		before := obs.activeBefore
		obs.mu.Unlock()
		if before != nil {
			return before(msg)
		}
		return true
	}, func(req *nats.Msg, reply []byte) {
		if req.Subject == bus.IntakeDeliveryFenceSubject || req.Subject == heldFenceSubject {
			var ack nats.PubAck
			if json.Unmarshal(reply, &ack) == nil && ack.Stream != "" && ack.Sequence > 0 {
				kind := "delivery"
				if req.Subject == heldFenceSubject {
					kind = "held"
				}
				cap := crashFenceCapture{
					Kind:                kind,
					Subject:             req.Subject,
					ExpectedStream:      req.Header.Get(nats.ExpectedStreamHdr),
					ExpectedLastSubjSeq: req.Header.Get(nats.ExpectedLastSubjSeqHdr),
					GuardedSubject:      req.Header.Get(jetstream.ExpectedLastSubjSeqSubjHeader),
					AckStream:           ack.Stream,
					AckSequence:         ack.Sequence,
					Duplicate:           ack.Duplicate,
					ObservedAt:          time.Now().UTC(),
				}
				obs.mu.Lock()
				obs.fences = append(obs.fences, cap)
				obs.mu.Unlock()
			}
		}
		obs.mu.Lock()
		after := obs.activeAfter
		obs.mu.Unlock()
		if after != nil {
			after(req, reply)
		}
	})
	t.Cleanup(obs.clearBarrier)
	return obs
}

func (o *crashWireObserver) URL() string { return o.proxy.URL() }

func (o *crashWireObserver) Connections() int { return o.proxy.Connections() }

func (o *crashWireObserver) setBarrier(before func(*nats.Msg) bool, after func(*nats.Msg, []byte)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.activeBefore = before
	o.activeAfter = after
}

func (o *crashWireObserver) clearBarrier() {
	o.setBarrier(nil, nil)
}

func (o *crashWireObserver) snapshotFences() []crashFenceCapture {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]crashFenceCapture, len(o.fences))
	copy(out, o.fences)
	return out
}

func (o *crashWireObserver) snapshotReclaimPasses() []crashReclaimPass {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]crashReclaimPass, len(o.reclaimPasses))
	copy(out, o.reclaimPasses)
	return out
}

// crashReclaimFailedLine is the processor's log line for a reclaim pass that returned an error
// (processor.runReclaim). runReclaim logs it and still starts ReclaimPending, so on the wire a
// body pass that failed looks like one that succeeded.
const crashReclaimFailedLine = "intake reclaim failed"

// crashRejectedReclaimPass is a complete body-reclaim pass the processor's log shows failed, with
// each crashReclaimFailedLine row logged within it.
type crashRejectedReclaimPass struct {
	Pass     crashReclaimPass `json:"pass"`
	Failures []map[string]any `json:"failures"`
}

// crashReclaimPassFailures answers each crashReclaimFailedLine row of rows whose time falls within
// pass, from its body listing through the pending listing that ends it. The processor logs a body
// pass's failure before ReclaimPending starts its listing, so the failure of the pass is within it
// and already written to the log when the pass is observed complete. The error is non-nil where
// readErr shows the log was not read whole, or a crashReclaimFailedLine row has no RFC 3339 time:
// a log not inspected whole is no proof that a pass succeeded.
func crashReclaimPassFailures(pass crashReclaimPass, rows []map[string]any, readErr error) ([]map[string]any, error) {
	var failures []map[string]any
	inspectionErr := readErr
	if readErr != nil {
		inspectionErr = fmt.Errorf("the processor log was not read whole: %w", readErr)
	}
	for _, row := range rows {
		if msg, _ := row["msg"].(string); msg != crashReclaimFailedLine {
			continue
		}
		text, _ := row["time"].(string)
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			inspectionErr = errors.Join(inspectionErr, fmt.Errorf("a %q row of %v has no RFC 3339 time %q: %w", crashReclaimFailedLine, row["_log_file"], text, err))
			continue
		}
		if !at.Before(pass.StartedAt) && !at.After(pass.FinishedAt) {
			failures = append(failures, row)
		}
	}
	return failures, inspectionErr
}

// awaitReclaimPassAfter waits until one complete body-reclaim pass that starts strictly after
// afterTime ran with no failure, and answers it with each earlier pass after afterTime that
// failed. A pass is complete once runReclaim moves on to ReclaimPending, which it does after a
// failed body pass too, so each complete pass is judged by the log at logPath of the processor
// generation that ran it (crashReclaimPassFailures): a pass with a failure logged within it is
// rejected and the wait goes on to the next, and a pass whose log was not read whole is neither
// accepted nor rejected, so its log is read again. At the bound the wait fails the test, naming
// each rejected pass and the last inspection error.
func (o *crashWireObserver) awaitReclaimPassAfter(t testing.TB, afterTime time.Time, timeout time.Duration, logPath string) (crashReclaimPass, []crashRejectedReclaimPass) {
	t.Helper()
	deadline := time.Now().Add(waitBound(t, timeout))
	var rejected []crashRejectedReclaimPass
	var inspectionErr error
	for {
		var candidates []crashReclaimPass
		for _, pass := range o.snapshotReclaimPasses() {
			if pass.StartedAt.After(afterTime) {
				candidates = append(candidates, pass)
			}
		}
		if len(candidates) > len(rejected) {
			rows, readErr := crashReadFileJSONLogs(logPath)
			inspectionErr = nil
			for _, pass := range candidates[len(rejected):] {
				failures, err := crashReclaimPassFailures(pass, rows, readErr)
				if len(failures) > 0 {
					rejected = append(rejected, crashRejectedReclaimPass{Pass: pass, Failures: failures})
					continue
				}
				if err != nil {
					inspectionErr = err
					break
				}
				return pass, rejected
			}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("no complete processor reclaim pass without a logged failure started after %s within %s: rejected passes %+v, last log inspection error: %v",
				afterTime.Format(time.RFC3339Nano), timeout, rejected, inspectionErr)
		}
		wait := min(remaining, time.Second)
		timer := time.NewTimer(wait)
		select {
		case <-o.reclaimNotify:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// crashKillRecord is persisted to kills.jsonl for every SIGKILL and fault probe.
type crashKillRecord struct {
	Point              string    `json:"point"`
	Iteration          int       `json:"iteration"`
	Program            string    `json:"program"`
	DeliveryID         string    `json:"delivery_id,omitempty"`
	Route              string    `json:"route,omitempty"`
	Event              string    `json:"event,omitempty"`
	Token              string    `json:"token,omitempty"`
	Attempt            string    `json:"attempt,omitempty"`
	ObjectName         string    `json:"object_name,omitempty"`
	HeadRepo           string    `json:"head_repo,omitempty"`
	HeadPR             int       `json:"head_pr,omitempty"`
	HeadSHA            string    `json:"head_sha,omitempty"`
	OldPID             int       `json:"old_pid"`
	NewPID             int       `json:"new_pid"`
	Signal             string    `json:"signal,omitempty"`
	ExitCode           int       `json:"exit_code,omitempty"`
	ServerAckStream    string    `json:"server_ack_stream,omitempty"`
	ServerAckSequence  uint64    `json:"server_ack_sequence,omitempty"`
	BlockedSubject     string    `json:"blocked_subject,omitempty"`
	HTTPStatus         int       `json:"http_status"`
	HTTPError          string    `json:"http_error,omitempty"`
	ClientAckConsumed  *bool     `json:"client_ack_consumed,omitempty"`
	BodyPresent        bool      `json:"body_present,omitempty"`
	DeliveryAbsent     bool      `json:"delivery_absent,omitempty"`
	SettledMarkedPrior bool      `json:"settled_marked_prior,omitempty"`
	ProxyConnections   int       `json:"proxy_connections"`
	ObservedAt         time.Time `json:"observed_at"`
	Anomaly            string    `json:"anomaly,omitempty"`
}

func crashSIGKILL(t testing.TB, p *Program) (pid int, killedBySIGKILL bool, signalName string) {
	t.Helper()
	pid = p.PID()
	p.Kill(t)
	ws, ok := p.current.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok {
		return pid, false, ""
	}
	return pid, ws.Signaled() && ws.Signal() == syscall.SIGKILL, ws.Signal().String()
}

func crashSendGitHubRaw(stack *Stack, deliveryID, event string, body []byte) (int, error) {
	secret := stack.Receiver().Env["ENVOY_GITHUB_WEBHOOK_SECRET"]
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	headers := map[string]string{
		"X-Hub-Signature-256":                    "sha256=" + hex.EncodeToString(mac.Sum(nil)),
		"X-GitHub-Delivery":                      deliveryID,
		"X-GitHub-Event":                         event,
		"X-GitHub-Hook-ID":                       GitHubHookID,
		"X-GitHub-Hook-Installation-Target-Type": "integration",
		"X-GitHub-Hook-Installation-Target-ID":   GitHubAppID,
	}
	return crashPostRaw(stack.Receiver().Address, "/webhook/github", body, headers)
}

func crashSendSlackRaw(stack *Stack, body []byte) (int, error) {
	secret := stack.Receiver().Env["ENVOY_SLACK_SIGNING_SECRET"]
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = io.WriteString(mac, "v0:"+stamp+":")
	_, _ = mac.Write(body)
	headers := map[string]string{
		"X-Slack-Request-Timestamp": stamp,
		"X-Slack-Signature":         "v0=" + hex.EncodeToString(mac.Sum(nil)),
	}
	return crashPostRaw(stack.Receiver().Address, "/webhook/slack", body, headers)
}

func crashPostRaw(addr, path string, body []byte, headers map[string]string) (int, error) {
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Transport: localHTTP.Transport, Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// crashKillReceiverAfterBodyAckBeforeDeliveryAck kills the receiver with
// SIGKILL after OBJ_envoy_intake_bodies acknowledges the large body (>512 KiB)
// and before ENVOY_INTAKE_DELIVERIES receives or acknowledges the delivery.
func crashKillReceiverAfterBodyAckBeforeDeliveryAck(
	t testing.TB,
	stack *Stack,
	recvObs *crashWireObserver,
	rec *crashRecorder,
	point string,
	iter int,
	route delivery.Route,
	event string,
	senderID string,
	body []byte,
) crashKillRecord {
	t.Helper()
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	identity, err := delivery.NewIdentity(route, senderID, digest)
	if err != nil {
		t.Fatalf("build identity for %s/%d: %v", point, iter, err)
	}
	token := identity.Token()
	objPrefix := string(route) + "." + token + "." + digest + "."
	deliveryPrefix := bus.IntakeDeliverySubjects + "." + string(route) + "." + token + "."
	metaSubjectPrefix := "$O." + bus.IntakeBodiesBucket + ".M."

	type blockInfo struct {
		subject string
		anomaly string
	}
	var metaMu sync.Mutex
	var metaAck nats.PubAck
	var objectName string
	blocked := make(chan blockInfo, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	defer letGo()

	recvObs.setBarrier(func(msg *nats.Msg) bool {
		if strings.HasPrefix(msg.Subject, deliveryPrefix) {
			select {
			case blocked <- blockInfo{subject: msg.Subject}:
			default:
			}
			<-release
			return false
		}
		if strings.HasPrefix(msg.Subject, "notifications.") && senderID != "" {
			var env contracts.Envelope
			if json.Unmarshal(msg.Data, &env) == nil && env.SourceEventID == senderID {
				select {
				case blocked <- blockInfo{subject: msg.Subject, anomaly: "receiver published directly to notifications instead of ENVOY_INTAKE_DELIVERIES"}:
				default:
				}
				<-release
				return false
			}
		}
		return true
	}, func(req *nats.Msg, reply []byte) {
		if !strings.HasPrefix(req.Subject, metaSubjectPrefix) {
			return
		}
		var info nats.ObjectInfo
		if json.Unmarshal(req.Data, &info) != nil || !strings.HasPrefix(info.Name, objPrefix) {
			return
		}
		var ack nats.PubAck
		if json.Unmarshal(reply, &ack) == nil && ack.Stream == "OBJ_"+bus.IntakeBodiesBucket && ack.Sequence > 0 {
			metaMu.Lock()
			metaAck = ack
			objectName = info.Name
			metaMu.Unlock()
		}
	})
	defer recvObs.clearBarrier()

	type httpResult struct {
		status int
		err    error
	}
	httpDone := make(chan httpResult, 1)
	go func() {
		var status int
		var sendErr error
		if route == delivery.GitHub {
			status, sendErr = crashSendGitHubRaw(stack, senderID, event, body)
		} else {
			status, sendErr = crashSendSlackRaw(stack, body)
		}
		httpDone <- httpResult{status: status, err: sendErr}
	}()

	var hit blockInfo
	select {
	case hit = <-blocked:
	case res := <-httpDone:
		t.Fatalf("%s[%d]: receiver answered early (status=%d err=%v) before delivery publish barrier", point, iter, res.status, res.err)
	case <-time.After(waitBound(t, 30*time.Second)):
		t.Fatalf("%s[%d]: timed out waiting for delivery publish barrier after body ack\nreceiver:\n%s", point, iter, stack.Receiver().LogTail(40))
	}

	metaMu.Lock()
	gotMetaAck := metaAck
	gotObject := objectName
	metaMu.Unlock()

	_, js := stack.Provisioning(t)
	bodyPresent := false
	if gotObject != "" {
		objects, err := js.ObjectStore(bus.IntakeBodiesBucket)
		if err == nil {
			if storedBytes, err := objects.GetBytes(gotObject); err == nil && bytes.Equal(storedBytes, body) {
				bodyPresent = true
			}
		}
	}
	deliveryAbsent := false
	attempt := ""
	if strings.HasPrefix(hit.subject, deliveryPrefix) {
		attempt = strings.TrimPrefix(hit.subject, deliveryPrefix)
		if _, err := js.GetLastMsg(bus.IntakeDeliveriesStream, hit.subject); errors.Is(err, nats.ErrMsgNotFound) {
			deliveryAbsent = true
		}
	}

	// Confirm HTTP request has not answered prior to SIGKILL.
	select {
	case res := <-httpDone:
		t.Fatalf("%s[%d]: receiver answered HTTP %d (err=%v) before SIGKILL", point, iter, res.status, res.err)
	default:
	}

	oldPID, isSIGKILL, sigName := crashSIGKILL(t, stack.Receiver())
	letGo()
	recvObs.clearBarrier()

	var hr httpResult
	select {
	case hr = <-httpDone:
	case <-time.After(waitBound(t, 15*time.Second)):
		t.Fatalf("%s[%d]: HTTP client did not unblock after receiver SIGKILL", point, iter)
	}

	connsBefore := recvObs.Connections()
	stack.Receiver().Start(t)
	newPID := stack.Receiver().PID()
	connsAfter := recvObs.Connections()

	record := crashKillRecord{
		Point:             point,
		Iteration:         iter,
		Program:           "receiver",
		DeliveryID:        senderID,
		Route:             string(route),
		Event:             event,
		Token:             token,
		Attempt:           attempt,
		ObjectName:        gotObject,
		OldPID:            oldPID,
		NewPID:            newPID,
		Signal:            sigName,
		ServerAckStream:   gotMetaAck.Stream,
		ServerAckSequence: gotMetaAck.Sequence,
		BlockedSubject:    hit.subject,
		HTTPStatus:        hr.status,
		BodyPresent:       bodyPresent,
		DeliveryAbsent:    deliveryAbsent,
		ProxyConnections:  connsAfter,
		ObservedAt:        time.Now().UTC(),
		Anomaly:           hit.anomaly,
	}
	if hr.err != nil {
		record.HTTPError = hr.err.Error()
	}
	if !isSIGKILL || newPID == oldPID || connsAfter <= connsBefore {
		record.Anomaly = strings.TrimSpace(record.Anomaly + fmt.Sprintf(" sigkill=%t oldPID=%d newPID=%d conns=%d->%d", isSIGKILL, oldPID, newPID, connsBefore, connsAfter))
	}
	rec.appendJSONL(t, "kills.jsonl", record)
	return record
}

// crashKillReceiverAfterDeliveryAckBeforeAnswer kills the receiver with SIGKILL
// after ENVOY_INTAKE_DELIVERIES produces a committed publish acknowledgement on
// the server and before the HTTP response is sent. The server ack is held on the
// wire proxy so client_ack_consumed is explicitly recorded as false.
func crashKillReceiverAfterDeliveryAckBeforeAnswer(
	t testing.TB,
	stack *Stack,
	recvObs *crashWireObserver,
	rec *crashRecorder,
	iter int,
	event string,
	deliveryID string,
	body []byte,
) crashKillRecord {
	t.Helper()
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	identity, err := delivery.NewIdentity(delivery.GitHub, deliveryID, digest)
	if err != nil {
		t.Fatalf("build identity for receiver-stream-ack/%d: %v", iter, err)
	}
	token := identity.Token()
	deliveryPrefix := bus.IntakeDeliverySubjects + ".github." + token + "."

	type ackCapture struct {
		subject string
		ack     nats.PubAck
		anomaly string
	}
	acked := make(chan ackCapture, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	defer letGo()

	var caught atomic.Bool
	recvObs.setBarrier(nil, func(req *nats.Msg, reply []byte) {
		isDelivery := strings.HasPrefix(req.Subject, deliveryPrefix)
		isUnexpectedNotif := false
		if !isDelivery && strings.HasPrefix(req.Subject, "notifications.") {
			var env contracts.Envelope
			if json.Unmarshal(req.Data, &env) == nil && env.SourceEventID == deliveryID {
				isUnexpectedNotif = true
			}
		}
		if !isDelivery && !isUnexpectedNotif {
			return
		}
		var ack nats.PubAck
		if json.Unmarshal(reply, &ack) != nil || ack.Sequence == 0 {
			return
		}
		if !caught.CompareAndSwap(false, true) {
			return
		}
		anomaly := ""
		if isUnexpectedNotif || ack.Stream != bus.IntakeDeliveriesStream {
			anomaly = fmt.Sprintf("receiver committed publish to stream %q on subject %q instead of %s", ack.Stream, req.Subject, bus.IntakeDeliveriesStream)
		}
		acked <- ackCapture{subject: req.Subject, ack: ack, anomaly: anomaly}
		// Hold server ack from reaching the receiver socket until SIGKILL completes.
		<-release
	})
	defer recvObs.clearBarrier()

	type httpResult struct {
		status int
		err    error
	}
	httpDone := make(chan httpResult, 1)
	go func() {
		status, sendErr := crashSendGitHubRaw(stack, deliveryID, event, body)
		httpDone <- httpResult{status: status, err: sendErr}
	}()

	var hit ackCapture
	select {
	case hit = <-acked:
	case res := <-httpDone:
		t.Fatalf("receiver-stream-ack[%d]: receiver answered HTTP %d (err=%v) before delivery ack capture", iter, res.status, res.err)
	case <-time.After(waitBound(t, 30*time.Second)):
		t.Fatalf("receiver-stream-ack[%d]: timed out waiting for server delivery ack\nreceiver:\n%s", iter, stack.Receiver().LogTail(40))
	}

	select {
	case res := <-httpDone:
		t.Fatalf("receiver-stream-ack[%d]: receiver answered HTTP %d (err=%v) before SIGKILL", iter, res.status, res.err)
	default:
	}

	oldPID, isSIGKILL, sigName := crashSIGKILL(t, stack.Receiver())
	letGo()
	recvObs.clearBarrier()

	var hr httpResult
	select {
	case hr = <-httpDone:
	case <-time.After(waitBound(t, 15*time.Second)):
		t.Fatalf("receiver-stream-ack[%d]: HTTP client did not unblock after receiver SIGKILL", iter)
	}

	connsBefore := recvObs.Connections()
	stack.Receiver().Start(t)
	newPID := stack.Receiver().PID()
	connsAfter := recvObs.Connections()

	attempt := strings.TrimPrefix(hit.subject, deliveryPrefix)
	clientConsumed := false
	record := crashKillRecord{
		Point:             "receiver-after-stream-ack-before-answer",
		Iteration:         iter,
		Program:           "receiver",
		DeliveryID:        deliveryID,
		Route:             string(delivery.GitHub),
		Event:             event,
		Token:             token,
		Attempt:           attempt,
		OldPID:            oldPID,
		NewPID:            newPID,
		Signal:            sigName,
		ServerAckStream:   hit.ack.Stream,
		ServerAckSequence: hit.ack.Sequence,
		BlockedSubject:    hit.subject,
		HTTPStatus:        hr.status,
		ClientAckConsumed: &clientConsumed,
		ProxyConnections:  connsAfter,
		ObservedAt:        time.Now().UTC(),
		Anomaly:           hit.anomaly,
	}
	if hr.err != nil {
		record.HTTPError = hr.err.Error()
	}
	if !isSIGKILL || newPID == oldPID || connsAfter <= connsBefore {
		record.Anomaly = strings.TrimSpace(record.Anomaly + fmt.Sprintf(" sigkill=%t oldPID=%d newPID=%d conns=%d->%d", isSIGKILL, oldPID, newPID, connsBefore, connsAfter))
	}
	rec.appendJSONL(t, "kills.jsonl", record)
	return record
}

// crashKillProcessorAfterTakeBeforeFirstPublish kills the processor with SIGKILL
// after it takes deliveryID from envoy-intake-github and before its first
// envelope publish reaches ENVOY_NOTIFICATIONS.
func crashKillProcessorAfterTakeBeforeFirstPublish(
	t testing.TB,
	stack *Stack,
	procObs *crashWireObserver,
	rec *crashRecorder,
	ledger *crashLedger,
	iter int,
	event string,
	deliveryID string,
	body []byte,
) crashKillRecord {
	t.Helper()
	blocked := make(chan string, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	defer letGo()

	var caught atomic.Bool
	procObs.setBarrier(func(msg *nats.Msg) bool {
		if !strings.HasPrefix(msg.Subject, "notifications.") {
			return true
		}
		var env contracts.Envelope
		if json.Unmarshal(msg.Data, &env) != nil || env.SourceEventID != deliveryID {
			return true
		}
		if !caught.CompareAndSwap(false, true) {
			return false
		}
		blocked <- msg.Subject
		<-release
		return false
	}, nil)
	defer procObs.clearBarrier()

	sentAt := time.Now().UTC()
	status := stack.SendGitHub(t, deliveryID, event, body)
	if status != http.StatusOK {
		t.Fatalf("processor-after-take[%d]: receiver returned %d, want 200", iter, status)
	}
	ledger.recordGitHub(t, deliveryID, event, body, sentAt, status, "processor-take-kill")

	var blockedSubject string
	select {
	case blockedSubject = <-blocked:
	case <-time.After(waitBound(t, 45*time.Second)):
		t.Fatalf("processor-after-take[%d]: timed out waiting for first publish attempt of %s\nprocessor:\n%s", iter, deliveryID, stack.Processor().LogTail(50))
	}

	_, js := stack.Provisioning(t)
	ci, err := js.ConsumerInfo(bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable)
	anomaly := ""
	if err != nil {
		anomaly = fmt.Sprintf("consumer info error: %v", err)
	} else if ci.NumAckPending < 1 {
		anomaly = fmt.Sprintf("expected NumAckPending >= 1 on %s, got %d", bus.IntakeGitHubDurable, ci.NumAckPending)
	}

	oldPID, isSIGKILL, sigName := crashSIGKILL(t, stack.Processor())
	letGo()
	procObs.clearBarrier()

	connsBefore := procObs.Connections()
	stack.Processor().Start(t)
	newPID := stack.Processor().PID()
	connsAfter := procObs.Connections()
	if !isSIGKILL || newPID == oldPID || connsAfter <= connsBefore {
		anomaly = strings.TrimSpace(anomaly + fmt.Sprintf(" sigkill=%t oldPID=%d newPID=%d conns=%d->%d", isSIGKILL, oldPID, newPID, connsBefore, connsAfter))
	}

	record := crashKillRecord{
		Point:            "processor-after-take-before-first-publish",
		Iteration:        iter,
		Program:          "processor",
		DeliveryID:       deliveryID,
		Route:            string(delivery.GitHub),
		Event:            event,
		OldPID:           oldPID,
		NewPID:           newPID,
		Signal:           sigName,
		BlockedSubject:   blockedSubject,
		HTTPStatus:       status,
		ProxyConnections: connsAfter,
		ObservedAt:       time.Now().UTC(),
		Anomaly:          anomaly,
	}
	rec.appendJSONL(t, "kills.jsonl", record)
	return record
}

// crashKillProcessorBetweenTwoPublishes kills the processor with SIGKILL after
// the first envelope of a multi-envelope delivery is committed and acknowledged
// by ENVOY_NOTIFICATIONS, and before the second envelope reaches NATS.
func crashKillProcessorBetweenTwoPublishes(
	t testing.TB,
	stack *Stack,
	procObs *crashWireObserver,
	rec *crashRecorder,
	ledger *crashLedger,
	iter int,
	event string,
	deliveryID string,
	body []byte,
	expectedTopics []string,
) crashKillRecord {
	t.Helper()
	if len(expectedTopics) < 2 {
		t.Fatalf("processor-between-publishes[%d]: need >= 2 expected topics, got %d", iter, len(expectedTopics))
	}
	var firstMu sync.Mutex
	var firstAck nats.PubAck
	var firstCommitted atomic.Bool

	secondBlocked := make(chan string, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	defer letGo()

	var caughtSecond atomic.Bool
	procObs.setBarrier(func(msg *nats.Msg) bool {
		if msg.Subject != expectedTopics[1] {
			return true
		}
		var env contracts.Envelope
		if json.Unmarshal(msg.Data, &env) != nil || env.SourceEventID != deliveryID {
			return true
		}
		if !caughtSecond.CompareAndSwap(false, true) {
			return false
		}
		secondBlocked <- msg.Subject
		<-release
		return false
	}, func(req *nats.Msg, reply []byte) {
		if req.Subject != expectedTopics[0] {
			return
		}
		var env contracts.Envelope
		if json.Unmarshal(req.Data, &env) != nil || env.SourceEventID != deliveryID {
			return
		}
		var ack nats.PubAck
		if json.Unmarshal(reply, &ack) == nil && ack.Stream == bus.Stream && ack.Sequence > 0 {
			firstMu.Lock()
			firstAck = ack
			firstMu.Unlock()
			firstCommitted.Store(true)
		}
	})
	defer procObs.clearBarrier()

	sentAt := time.Now().UTC()
	status := stack.SendGitHub(t, deliveryID, event, body)
	if status != http.StatusOK {
		t.Fatalf("processor-between-publishes[%d]: receiver returned %d, want 200", iter, status)
	}
	ledger.recordGitHub(t, deliveryID, event, body, sentAt, status, "processor-between-publishes-kill")

	var blockedSubject string
	select {
	case blockedSubject = <-secondBlocked:
	case <-time.After(waitBound(t, 45*time.Second)):
		t.Fatalf("processor-between-publishes[%d]: timed out waiting for second publish of %s\nprocessor:\n%s", iter, deliveryID, stack.Processor().LogTail(50))
	}

	firstMu.Lock()
	gotFirstAck := firstAck
	firstMu.Unlock()
	anomaly := ""
	if !firstCommitted.Load() || gotFirstAck.Sequence == 0 {
		anomaly = "first envelope publish acknowledgement was not observed before second publish"
	}

	oldPID, isSIGKILL, sigName := crashSIGKILL(t, stack.Processor())
	letGo()
	procObs.clearBarrier()

	connsBefore := procObs.Connections()
	stack.Processor().Start(t)
	newPID := stack.Processor().PID()
	connsAfter := procObs.Connections()
	if !isSIGKILL || newPID == oldPID || connsAfter <= connsBefore {
		anomaly = strings.TrimSpace(anomaly + fmt.Sprintf(" sigkill=%t oldPID=%d newPID=%d conns=%d->%d", isSIGKILL, oldPID, newPID, connsBefore, connsAfter))
	}

	record := crashKillRecord{
		Point:             "processor-between-two-publishes",
		Iteration:         iter,
		Program:           "processor",
		DeliveryID:        deliveryID,
		Route:             string(delivery.GitHub),
		Event:             event,
		OldPID:            oldPID,
		NewPID:            newPID,
		Signal:            sigName,
		ServerAckStream:   gotFirstAck.Stream,
		ServerAckSequence: gotFirstAck.Sequence,
		BlockedSubject:    blockedSubject,
		HTTPStatus:        status,
		ProxyConnections:  connsAfter,
		ObservedAt:        time.Now().UTC(),
		Anomaly:           anomaly,
	}
	rec.appendJSONL(t, "kills.jsonl", record)
	return record
}

// crashKillProcessorAfterSettlementPublishBeforeMark kills the processor with
// SIGKILL after ENVOY_NOTIFICATIONS commits and acknowledges the head's CI
// settlement envelope and before the MarkSettled KV update reaches envoy_ci_state.
func crashKillProcessorAfterSettlementPublishBeforeMark(
	t testing.TB,
	stack *Stack,
	procObs *crashWireObserver,
	rec *crashRecorder,
	ledger *crashLedger,
	iter int,
	owner, repoName string,
	head ReadersHead,
	deliveryID string,
	body []byte,
) crashKillRecord {
	t.Helper()
	ciKey := cistore.Key(owner, repoName, strconv.Itoa(head.Number), head.SHA)
	kvSubject := "$KV." + bus.CIStateBucket + "." + ciKey
	checksTopic := contracts.GithubSubject(owner, repoName, fmt.Sprintf("pr.%d.checks", head.Number))

	var ackMu sync.Mutex
	var settleAck nats.PubAck
	var published atomic.Bool

	markBlocked := make(chan string, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	defer letGo()

	var caughtMark atomic.Bool
	procObs.setBarrier(func(msg *nats.Msg) bool {
		if !published.Load() || msg.Subject != kvSubject {
			return true
		}
		if !bytes.Contains(msg.Data, []byte(`"settled_emitted":true`)) {
			return true
		}
		if !caughtMark.CompareAndSwap(false, true) {
			return false
		}
		markBlocked <- msg.Subject
		<-release
		return false
	}, func(req *nats.Msg, reply []byte) {
		if req.Subject != checksTopic {
			return
		}
		var env contracts.Envelope
		if json.Unmarshal(req.Data, &env) != nil || !strings.Contains(env.Payload, head.SHA) {
			return
		}
		var ack nats.PubAck
		if json.Unmarshal(reply, &ack) == nil && ack.Stream == bus.Stream && ack.Sequence > 0 {
			ackMu.Lock()
			settleAck = ack
			ackMu.Unlock()
			published.Store(true)
		}
	})
	defer procObs.clearBarrier()

	sentAt := time.Now().UTC()
	status := stack.SendGitHub(t, deliveryID, "check_run", body)
	if status != http.StatusOK {
		t.Fatalf("processor-settlement-kill[%d]: receiver returned %d, want 200", iter, status)
	}
	ledger.recordGitHub(t, deliveryID, "check_run", body, sentAt, status, "processor-settlement-kill")

	var blockedSubject string
	select {
	case blockedSubject = <-markBlocked:
	case <-time.After(waitBound(t, 45*time.Second)):
		t.Fatalf("processor-settlement-kill[%d]: timed out waiting for MarkSettled barrier on %s\nprocessor:\n%s", iter, ciKey, stack.Processor().LogTail(60))
	}

	ackMu.Lock()
	gotAck := settleAck
	ackMu.Unlock()

	nc, js := stack.Provisioning(t)
	reader, err := cistore.OpenReader(nc, js)
	if err != nil {
		t.Fatalf("open CI reader: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, present, err := reader.Head(ctx, owner, repoName, strconv.Itoa(head.Number), head.SHA)
	if err != nil {
		t.Fatalf("read CI state %s before kill: %v", ciKey, err)
	}
	anomaly := ""
	if !present {
		anomaly = "CI record absent before settlement mark kill"
	} else if state.SettledEmitted {
		anomaly = "CI record already marked settled before kill"
	}

	oldPID, isSIGKILL, sigName := crashSIGKILL(t, stack.Processor())
	letGo()
	procObs.clearBarrier()

	connsBefore := procObs.Connections()
	stack.Processor().Start(t)
	newPID := stack.Processor().PID()
	connsAfter := procObs.Connections()
	if !isSIGKILL || newPID == oldPID || connsAfter <= connsBefore {
		anomaly = strings.TrimSpace(anomaly + fmt.Sprintf(" sigkill=%t oldPID=%d newPID=%d conns=%d->%d", isSIGKILL, oldPID, newPID, connsBefore, connsAfter))
	}

	record := crashKillRecord{
		Point:              "processor-after-settlement-publish-before-mark",
		Iteration:          iter,
		Program:            "processor",
		DeliveryID:         deliveryID,
		Route:              string(delivery.GitHub),
		Event:              "check_run",
		HeadRepo:           owner + "/" + repoName,
		HeadPR:             head.Number,
		HeadSHA:            head.SHA,
		OldPID:             oldPID,
		NewPID:             newPID,
		Signal:             sigName,
		ServerAckStream:    gotAck.Stream,
		ServerAckSequence:  gotAck.Sequence,
		BlockedSubject:     blockedSubject,
		HTTPStatus:         status,
		SettledMarkedPrior: state.SettledEmitted,
		ProxyConnections:   connsAfter,
		ObservedAt:         time.Now().UTC(),
		Anomaly:            anomaly,
	}
	rec.appendJSONL(t, "kills.jsonl", record)
	return record
}

// crashProbeAdminFault exercises the built-program POST /admin/fault endpoint
// as an additional real-program probe (exit code 3 after settlement publish and
// before mark), without replacing any of the 20 literal SIGKILL rows.
func crashProbeAdminFault(
	t testing.TB,
	stack *Stack,
	procObs *crashWireObserver,
	rec *crashRecorder,
	ledger *crashLedger,
	owner, repoName string,
	head ReadersHead,
	deliveryID string,
	body []byte,
) crashKillRecord {
	t.Helper()
	repo := owner + "/" + repoName
	payload, err := json.Marshal(map[string]string{"repository": repo, "sha": head.SHA})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, "http://"+stack.Processor().Address+"/admin/fault", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := localHTTP.Do(req)
	if err != nil {
		t.Fatalf("POST /admin/fault: %v", err)
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /admin/fault answered %d (%s), want 204", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	oldPID := stack.Processor().PID()
	oldLog := stack.Processor().LogPath
	oldInstance := stack.Processor().current

	sentAt := time.Now().UTC()
	status := stack.SendGitHub(t, deliveryID, "check_run", body)
	if status != http.StatusOK {
		t.Fatalf("admin-fault probe check_run returned %d, want 200", status)
	}
	ledger.recordGitHub(t, deliveryID, "check_run", body, sentAt, status, "admin-fault-probe")

	if !awaitExit(oldInstance, waitBound(t, 45*time.Second)) {
		t.Fatalf("processor did not exit after armed POST /admin/fault for %s@%s\nprocessor:\n%s", repo, head.SHA, stack.Processor().LogTail(60))
	}
	exitCode := oldInstance.exit

	nc, js := stack.Provisioning(t)
	reader, err := cistore.OpenReader(nc, js)
	if err != nil {
		t.Fatalf("open CI reader after admin fault: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, present, err := reader.Head(ctx, owner, repoName, strconv.Itoa(head.Number), head.SHA)
	if err != nil {
		t.Fatalf("read CI state after admin fault: %v", err)
	}
	loggedFault := false
	faultLogs, logErr := crashReadFileJSONLogs(oldLog)
	for _, line := range faultLogs {
		if msg, _ := line["msg"].(string); msg == "intake fault fired after settlement publish before mark" {
			if r, _ := line["repository"].(string); strings.EqualFold(r, repo) {
				if s, _ := line["sha"].(string); strings.EqualFold(s, head.SHA) {
					loggedFault = true
				}
			}
		}
	}

	connsBefore := procObs.Connections()
	stack.Processor().Start(t)
	newPID := stack.Processor().PID()
	connsAfter := procObs.Connections()

	anomaly := ""
	if exitCode != 3 {
		anomaly = fmt.Sprintf("expected exit code 3, got %d", exitCode)
	}
	if logErr != nil {
		anomaly = strings.TrimSpace(anomaly + " fault log inspection failed: " + stack.clean(logErr.Error()))
	}
	if !loggedFault {
		anomaly = strings.TrimSpace(anomaly + " missing fault-fired log line")
	}
	if !present || state.SettledEmitted {
		anomaly = strings.TrimSpace(anomaly + fmt.Sprintf(" CI state present=%t settled=%t", present, state.SettledEmitted))
	}
	if newPID == oldPID || connsAfter <= connsBefore {
		anomaly = strings.TrimSpace(anomaly + fmt.Sprintf(" restart pid=%d->%d conns=%d->%d", oldPID, newPID, connsBefore, connsAfter))
	}

	record := crashKillRecord{
		Point:              "processor-admin-fault-probe",
		Iteration:          0,
		Program:            "processor",
		DeliveryID:         deliveryID,
		Route:              string(delivery.GitHub),
		Event:              "check_run",
		HeadRepo:           repo,
		HeadPR:             head.Number,
		HeadSHA:            head.SHA,
		OldPID:             oldPID,
		NewPID:             newPID,
		ExitCode:           exitCode,
		HTTPStatus:         status,
		SettledMarkedPrior: state.SettledEmitted,
		ProxyConnections:   connsAfter,
		ObservedAt:         time.Now().UTC(),
		Anomaly:            anomaly,
	}
	rec.appendJSONL(t, "kills.jsonl", record)
	return record
}

func crashAwaitDurablesDrained(t testing.TB, js nats.JetStreamContext, timeout time.Duration) {
	t.Helper()
	var last string
	ok := testwait.Holds(waitBound(t, timeout), 150*time.Millisecond, func() bool {
		info, err := js.StreamInfo(bus.IntakeDeliveriesStream)
		if err != nil {
			last = err.Error()
			return false
		}
		gh, err := js.ConsumerInfo(bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable)
		if err != nil {
			last = err.Error()
			return false
		}
		sl, err := js.ConsumerInfo(bus.IntakeDeliveriesStream, bus.IntakeSlackDurable)
		if err != nil {
			last = err.Error()
			return false
		}
		last = fmt.Sprintf("stream.msgs=%d github(pending=%d,ack=%d) slack(pending=%d,ack=%d)",
			info.State.Msgs, gh.NumPending, gh.NumAckPending, sl.NumPending, sl.NumAckPending)
		return info.State.Msgs == 0 && gh.NumPending == 0 && gh.NumAckPending == 0 && sl.NumPending == 0 && sl.NumAckPending == 0
	})
	if !ok {
		t.Fatalf("intake durables did not drain within %s (%s)", timeout, last)
	}
}
