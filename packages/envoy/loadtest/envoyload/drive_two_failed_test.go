package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/unansweredrelay"
)

const (
	failedTestDirect = "$JS.API.DIRECT.GET.KV_envoy_sessions.$KV.envoy_sessions.ses-a"
	failedTestLeader = "$JS.API.STREAM.MSG.GET.KV_envoy_sessions"
)

func failedTestDenial(subject string) string {
	return `bus: NATS denied the publish to "` + subject + `": nats: permissions violation: Permissions Violation for Publish to "` + subject + `"`
}

func failedTestLogLine(text string) *DriveLogLine { return failedTestLogLineAt(judgeT0, text) }

func failedTestLogLineAt(begun time.Time, text string) *DriveLogLine {
	return &DriveLogLine{Log: madeOwnListener, Line: 1, Level: "WARN", Msg: leaderReadFailedLine, Attrs: map[string]string{
		"session_id": "ses-b", "error": text, "time": begun.Add(12500 * time.Millisecond).Format(time.RFC3339Nano),
	}}
}

func failedTestRequests() []FailedRequest { return failedTestRequestsAt(judgeT0) }

func failedTestRequestsAt(begun time.Time) []FailedRequest {
	at := func(ms int) time.Time { return begun.Add(time.Duration(ms) * time.Millisecond) }
	refusedAt := at(7502)
	return []FailedRequest{
		{Route: "GET /v1/registry/ses-a", Subject: failedTestDirect, Connection: 1, Outcome: requestUnanswered, SeenAt: at(0), EndedAt: at(10000),
			Status: 503, Body: `{"error":"envoy: the message bus did not answer: read session ses-a from the bucket: context deadline exceeded"}`,
			AnsweredAt: at(2000), AnswerFrom: answeredInHTTP, Names: []string{}},
		{Route: "DELETE /v1/sessions/ses-b", Subject: failedTestLeader, Connection: 1, Outcome: requestRefused, SeenAt: at(7501), RefusedAt: &refusedAt, EndedAt: at(12500),
			Status: 200, AnsweredAt: at(7500), AnswerFrom: answeredInLog, LogLine: failedTestLogLineAt(begun, "read key ses-b of KV bucket envoy_sessions from its stream's leader: "+failedTestDenial(failedTestLeader)),
			Names: []string{failedTestLeader}, AnsweredAfterRefusal: true},
	}
}

func parentTestRequests() []FailedRequest { return parentTestRequestsAt(judgeT0) }

func parentTestRequestsAt(begun time.Time) []FailedRequest {
	requests := failedTestRequestsAt(begun)
	requests[1].LogLine = failedTestLogLineAt(begun, "read session ses-b from the bucket: read key ses-b of KV bucket envoy_sessions from its stream's leader: context deadline exceeded")
	requests[1].Names = []string{}
	return requests
}

func headTestRequests() []FailedRequest {
	requests := failedTestRequests()
	refused := &requests[1]
	body, _ := json.Marshal(map[string]string{"error": "envoy: NATS refused the publish: read key ses-b of KV bucket envoy_sessions from its stream's leader: " + failedTestDenial(failedTestLeader)})
	refused.Status, refused.Body, refused.AnswerFrom, refused.LogLine = 403, string(body), answeredInHTTP, nil
	refused.AnsweredAt, refused.EndedAt, refused.AnsweredAfterRefusal = judgeT0.Add(7503*time.Millisecond), judgeT0.Add(7503*time.Millisecond), true
	return requests
}

// The clause of the two failed requests passes on two reads of one build that failed together, the
// refused one blaming its own subject alone, whether its answer is a log line, as before a session's
// delete read its key ahead of its answer, or that route's own HTTP answer. It takes neither two
// answers that name no failure nor a refused read that ended as a timeout, which is what a build shows
// whose unanswered read took the other's refusal. It asks nothing of what the unanswered read's answer
// names: the listener gives that answer before the refusal exists, at any build.
func TestTwoFailedRequestsPassOnlyWhereEachBlamesItsOwnSubject(t *testing.T) {
	t.Parallel()
	judge := func(t *testing.T, requests any) []string {
		t.Helper()
		var d jvDrive
		if err := json.Unmarshal(workloadRaw(map[string]any{"reads": []DriveRead{{Name: "requests", Value: requests}}}), &d); err != nil {
			t.Fatal(err)
		}
		return failedRequestIssues("two_failed_requests[0]", d, directReadWait)
	}
	for name, requests := range map[string][]FailedRequest{"a log line": failedTestRequests(), "an HTTP answer": headTestRequests()} {
		if issues := judge(t, requests); len(issues) > 0 {
			t.Errorf("two requests whose refusal is named in %s fail the clause: %q", name, issues)
		}
	}
	for _, row := range []struct {
		name, want string
		requests   []FailedRequest
		change     func(unanswered, refused *FailedRequest)
	}{
		{"both answered 200 with no error", "answered 200", failedTestRequests(), func(unanswered, refused *FailedRequest) {
			for _, r := range []*FailedRequest{unanswered, refused} {
				r.Status, r.Body, r.AnswerFrom, r.LogLine, r.Names = 200, "", answeredInHTTP, nil, []string{}
			}
		}},
		{"two answers that name no error", "not with an error", failedTestRequests(), func(unanswered, refused *FailedRequest) {
			unanswered.Body, refused.LogLine = `{}`, failedTestLogLine("")
		}},
		{"the refused read ended as a timeout", "does not name the refusal", parentTestRequests(), nil},
		{"the refused read's line is missing", "does not name the refusal", failedTestRequests(), func(_, refused *FailedRequest) { refused.LogLine = nil }},
		{"the refused read blames another subject too", "does not name the refusal", failedTestRequests(), func(_, refused *FailedRequest) {
			refused.LogLine = failedTestLogLine(failedTestDenial(failedTestLeader) + "; " + failedTestDenial(failedTestDirect))
		}},
		{"the refused read blames only the other's subject", "does not name the refusal", failedTestRequests(), func(_, refused *FailedRequest) {
			refused.LogLine = failedTestLogLine(failedTestDenial(failedTestDirect))
		}},
		{"one subject", "not on two subjects", failedTestRequests(), func(unanswered, _ *FailedRequest) { unanswered.Subject = failedTestLeader }},
		{"both refused", "not one that got no answer", failedTestRequests(), func(unanswered, _ *FailedRequest) { unanswered.Outcome = requestRefused }},
		{"two connections", "connections 2 and 1", failedTestRequests(), func(unanswered, _ *FailedRequest) { unanswered.Connection = 2 }},
		{"a refused read whose wait ends first", "did not fail at the same time", failedTestRequests(), func(_, refused *FailedRequest) { refused.SeenAt = judgeT0.Add(leaderReadWait) }},
		{"a refusal after the unanswered read ended", "did not fail at the same time", failedTestRequests(), func(_, refused *FailedRequest) {
			refused.SeenAt = judgeT0.Add(directReadWait)
			at := refused.SeenAt.Add(time.Millisecond)
			refused.RefusedAt = &at
		}},
		{"a refused read the proxy saw no refusal of", "did not fail at the same time", failedTestRequests(), func(_, refused *FailedRequest) { refused.RefusedAt = nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.change != nil {
				row.change(&row.requests[0], &row.requests[1])
			}
			if issues := judge(t, row.requests); !strings.Contains(strings.Join(issues, "\n"), row.want) {
				t.Errorf("the clause reads %q, want an issue that says %q", issues, row.want)
			}
		})
	}
	for name, requests := range map[string]any{"one request alone": failedTestRequests()[:1], "no request": []any{}, "another form": "two"} {
		if issues := judge(t, requests); len(issues) == 0 {
			t.Errorf("%s passes the clause", name)
		}
	}
}

// NATS answers a refused publish with a line that names its subject and not the request, in the
// order of the publishes on that connection. So the refusal of the drive's read is the one at the
// read's own place among its connection's, and any other between the two reads is counted: the
// unanswered read of a build before the fix can take that one, and the drive's own would then be
// named as if the build had the fix.
func TestAReadsRefusalIsTheOneAtItsPlaceOnItsConnection(t *testing.T) {
	t.Parallel()
	w := &readWatch{direct: failedTestDirect, leader: failedTestLeader}
	at := func(s int) time.Time { return judgeT0.Add(time.Duration(s) * time.Second) }
	publish := func(connection, s int, subject, key string) {
		w.see(unansweredrelay.Operation{Connection: connection, At: at(s), Subject: subject, Dropped: subject == failedTestDirect,
			Line: "PUB " + subject + " _INBOX.r 1\r\n", Payload: []byte(`{"last_by_subj":"$KV.envoy_sessions.` + key + `"}`)})
	}
	refuse := func(connection, s int, subject string) {
		w.see(unansweredrelay.Operation{Connection: connection, At: at(s), FromServer: true, Line: `-ERR 'Permissions Violation for Publish to "` + subject + `"'` + "\r\n"})
	}
	publish(1, 1, failedTestLeader, "ses-early")
	refuse(1, 2, failedTestLeader)
	publish(1, 3, failedTestDirect, "ses-a")
	publish(1, 4, failedTestLeader, "ses-b-other")
	publish(1, 5, failedTestLeader, "ses-b")
	publish(2, 5, failedTestLeader, "ses-c")
	refuse(2, 6, failedTestLeader)
	if _, _, ok := w.refusedRead("ses-b", at(3)); ok {
		t.Fatal("a read NATS has refused nothing for yet has a refusal")
	}
	refuse(1, 7, failedTestLeader)
	refuse(1, 8, "$JS.API.STREAM.PURGE.KV_envoy_sessions")
	refuse(1, 9, failedTestLeader)

	direct, ok := w.directRead(at(2))
	if !ok || direct.connection != 1 || !direct.at.Equal(at(3)) {
		t.Errorf("the dropped read is %+v (%t), want connection 1's at %s", direct, ok, at(3))
	}
	if _, ok := w.directRead(at(4)); ok {
		t.Error("a direct read from before the try counts as the try's")
	}
	read, refusal, ok := w.refusedRead("ses-b", at(3))
	if !ok || read.connection != 1 || !read.at.Equal(at(5)) || !refusal.at.Equal(at(9)) {
		t.Errorf("the read of ses-b is %s and its refusal %s (%t), want %s and %s: the second refusal is of the read before it", read.at, refusal.at, ok, at(5), at(9))
	}
	if n := w.refusals(1, at(3), at(10)); n != 2 {
		t.Errorf("connection 1 holds %d refused reads since the unanswered one, want the drive's own and one more", n)
	}
}

// A listener of a build from before /readyz serves no such route, and is ready once its /healthz
// says so: that route answers 200 while the listener still starts. A listener that serves /readyz is
// asked nothing else.
func TestAListenerFromBeforeReadyzIsReadyOnceItIsHealthy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		readyz bool
		asked  []string
	}{
		{"a build before /readyz", false, []string{"/readyz", "/healthz", "/healthz", "/v1"}},
		{"a build with /readyz", true, []string{"/readyz", "/readyz", "/v1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			asked := make(chan string, 64)
			calls := map[string]int{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked <- r.URL.Path
				calls[r.URL.Path]++
				first := calls[r.URL.Path] == 1
				switch {
				case r.URL.Path == "/readyz" && row.readyz && first:
					w.WriteHeader(http.StatusServiceUnavailable)
				case r.URL.Path == "/readyz" && row.readyz, r.URL.Path == "/healthz" && !first:
					_, _ = w.Write([]byte(`{"status":"healthy"}`))
				case r.URL.Path == "/healthz":
					_, _ = w.Write([]byte(`{"status":"starting"}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			w := &loadWorkload{opts: WorkloadRuntimeOptions{ReadyTimeout: 5 * time.Second, HTTP: server.Client()}, children: map[string]*ProcessSpool{}}
			if err := w.waitProgram(testwait.Context(t), ReplicaProcess{InstanceID: "old", Address: strings.TrimPrefix(server.URL, "http://")}, programListener); err != nil {
				t.Fatalf("the listener is not ready: %v", err)
			}
			close(asked)
			var got []string
			for path := range asked {
				got = append(got, path)
			}
			if !slices.Equal(got, row.asked) {
				t.Errorf("the listener was asked %q, want %q", got, row.asked)
			}
		})
	}
}

func refusedDelete(ctx context.Context, w *loadWorkload) error {
	w.recordMu.Lock()
	address := w.programs[len(w.programs)-1]["address"]
	w.recordMu.Unlock()
	const route = "/v1/sessions/ses-beside"
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, fmt.Sprintf("http://%s%s", address, route), nil)
	if err != nil {
		return err
	}
	setWorkloadIdentity(req.Header, route, w.apiToken)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusForbidden {
		err = fmt.Errorf("answered %d, want NATS's refusal", response.StatusCode)
	}
	return errors.Join(err, response.Body.Close())
}

// A drive whose listener ends before it serves anything is not made: its record names the start, holds
// no request, and leaves the run neither the drive's user nor a request to judge.
func TestADriveWhoseListenerDoesNotStartIsNotMade(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	w, _ := startWorkloadTestListeners(ctx, t, run, "load-two-failed-start")
	w.opts.Command = func(context.Context, string, ...string) *exec.Cmd { return exec.Command("false") }
	users := len(w.auth.Users)
	sessions := &workloadSessions{work: w, specs: map[string]SessionSpec{}, roles: map[string]string{}}
	e := &EventContext{}
	record, err := RunEvent(WithDriveHooks(ctx, w.driveHooks(e, sessions)), e, ScheduledEvent{Name: failedRequestsDrive, Phase: "steady"})
	if err == nil || record.Outcome != "failed" || !strings.Contains(err.Error(), "start the drive's listener") || !strings.Contains(err.Error(), "ended before readiness") {
		t.Errorf("the drive was %s: %v, want it failed at its listener's start", record.Outcome, err)
	}
	if requests, ok := record.Fields["requests"].([]FailedRequest); !ok || len(requests) != 0 {
		t.Errorf("the record holds %+v, want no request", record.Fields["requests"])
	}
	if len(w.auth.Users) != users {
		t.Errorf("the authorization holds %d users after the drive and held %d before it", len(w.auth.Users), users)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(map[string]any{failedRequestsDrive: []EventRecord{record}})))
	if err != nil {
		t.Fatal(err)
	}
	if err := resultsSchema(t, "#/$defs/drives").Validate(value); err != nil {
		t.Errorf("the failed record violates the results schema: %v", err)
	}
}

// The drive starts a listener of the build its run gives it, beside the run's own, on a NATS user
// that may not read a session's key from the leader and behind a proxy that drops one direct read,
// and that listener makes the two reads. The listener here is this checkout's: its delete of a
// session reads the key before it answers, so the refusal is in its HTTP answer. Another refused read
// of the listener falls between the first two, once the proxy has dropped the first, so the drive
// makes both again and says why. Then the listener, its user and its durable are gone, and the run's
// own listener never was the drive's. The drive takes the first read to end after two seconds here,
// inside the ten that the listener waits for it, so the two reads still overlap.
func TestTwoFailedRequestsAreMadeByAListenerOfTheDrivesBuild(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	run.effective.Builds = append(run.effective.Builds, BuildSpec{Program: programListener, Drive: failedRequestsDrive, Commit: driveTestBuild})
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	program := run.effective.Run.Programs[0]
	program.Generations[0].Address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
	w, _ := startWorkloadTestListeners(ctx, t, run, "load-two-failed", program)
	var binaries []string
	start := w.opts.Command
	w.opts.Command = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		binaries = append(binaries, name)
		return start(ctx, name, args...)
	}
	durables := func() []string {
		var names []string
		for name := range run.rig.js.ConsumerNames(bus.Stream) {
			names = append(names, name)
		}
		slices.Sort(names)
		return names
	}
	if directReadWait != bus.RequestTimeout {
		t.Errorf("the drive takes a listener to wait %s for a direct read, and this checkout's waits %s", directReadWait, bus.RequestTimeout)
	}
	w.opts.DirectReadWait = 2 * time.Second
	before := testwait.Until(t, "the run's listener to create "+bus.ListenerCIRepairsDurable+", which it does once it is ready", func() ([]string, bool) {
		names := durables()
		return names, slices.Contains(names, bus.ListenerCIRepairsDurable)
	})
	replicas, users := w.liveReplicas(), len(w.auth.Users)

	sessions := &workloadSessions{work: w, specs: map[string]SessionSpec{}, roles: map[string]string{}}
	disturbed, disturbErr := false, error(nil)
	e := &EventContext{Sleep: func(ctx context.Context, d time.Duration) error {
		until := time.Now().Add(d)
		if !disturbed {
			disturbed, disturbErr = true, refusedDelete(ctx, w)
		}
		return workloadSleep(ctx, time.Until(until))
	}}
	record, err := RunEvent(WithDriveHooks(ctx, w.driveHooks(e, sessions)), e, ScheduledEvent{Name: failedRequestsDrive, Phase: "steady"})
	if err != nil || record.Outcome != "made" {
		var log []byte
		for id, child := range w.children {
			if id != replicas[0].InstanceID {
				log, _ = child.Snapshot(ctx, run.store)
			}
		}
		t.Fatalf("the drive was %s: %v\n%s\n%s", record.Outcome, err, workloadRaw(record), log)
	}
	t.Logf("the record: %s", workloadRaw(record))
	if disturbErr != nil {
		t.Fatalf("the drive's listener took no other delete during the first try: %v", disturbErr)
	}
	if want := `{"discarded":["NATS refused other reads of ` + failedTestLeader + ` on the same connection beside the two: 1"],"tries":2}`; record.Evidence[0].Detail != want {
		t.Errorf("the drive's tries are %s, want %s", record.Evidence[0].Detail, want)
	}
	if record.Fields["build"] != driveTestBuild {
		t.Errorf("the record's build is %v, want the drive's own %s", record.Fields["build"], driveTestBuild)
	}
	if want := []string{filepath.Join(w.oc.WorkDir, "builds", "listener."+failedRequestsDrive)}; !slices.Equal(binaries, want) {
		t.Errorf("the drive ran %q, want the binary of its own build %q", binaries, want)
	}

	var written jvDrive
	if err := json.Unmarshal(workloadRaw(record), &written); err != nil {
		t.Fatal(err)
	}
	if issues := failedRequestIssues(failedRequestsDrive, written, w.opts.DirectReadWait); len(issues) > 0 {
		t.Errorf("the record does not pass drives.failed-requests: %q", issues)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(map[string]any{failedRequestsDrive: []EventRecord{record}})))
	if err != nil {
		t.Fatal(err)
	}
	if err := resultsSchema(t, "#/$defs/drives").Validate(value); err != nil {
		t.Errorf("the record violates the results schema: %v", err)
	}
	requests, err := driveReadAs[[]FailedRequest](written, "requests")
	if err != nil || len(requests) != 2 {
		t.Fatalf("the record holds %+v (%v), want two requests", requests, err)
	}
	unanswered, refused := requests[0], requests[1]
	if !strings.HasPrefix(unanswered.Route, "GET /v1/registry/") || !strings.HasPrefix(unanswered.Subject, "$JS.API.DIRECT.GET.KV_envoy_sessions.$KV.envoy_sessions.load-drive-"+harnessdrop.ControlMarker+"-unanswered-read-") ||
		unanswered.Status != http.StatusServiceUnavailable || unanswered.RefusedAt != nil || len(unanswered.Names) != 0 {
		t.Errorf("the unanswered request is %s, want a direct read of its session's key answered 503 that names no subject", workloadRaw(unanswered))
	}
	if !strings.HasPrefix(refused.Route, "DELETE /v1/sessions/") || refused.Subject != failedTestLeader || refused.Status != http.StatusForbidden ||
		refused.AnswerFrom != answeredInHTTP || !slices.Equal(refused.Names, []string{failedTestLeader}) {
		t.Errorf("the refused request is %s, want a read from the leader answered 403 that names its own subject", workloadRaw(refused))
	}

	if got := w.liveReplicas(); fmt.Sprint(got) != fmt.Sprint(replicas) {
		t.Errorf("the run's listeners are %+v, want %+v: the drive's is none of them", got, replicas)
	}
	if after := durables(); !slices.Equal(after, before) {
		t.Errorf("the stream's consumers are %q after the drive and were %q before it", after, before)
	}
	if len(w.auth.Users) != users {
		t.Errorf("the authorization holds %d users after the drive and held %d before it", len(w.auth.Users), users)
	}
	entry := w.programs[len(w.programs)-1]
	if entry["drive"] != failedRequestsDrive || entry["measured"] != false || entry["ended_at"] == nil {
		t.Errorf("the drive's listener is recorded as %+v, want it named as the drive's, not measured and ended", entry)
	}
}
