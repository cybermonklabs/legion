package webhook

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// publishedLine is the github published line of a push of sharedDelivery on topic, from the App
// targetID, with the stream's answer result to a publish that was not sent again, of a route with
// no bodies (body=none) whose delivery's body is bodyBytes long. The delivery, the key and the hook
// target's id are logged quoted (%q).
func publishedLine(topic, targetID, result string, bodyBytes int) string {
	return fmt.Sprintf("github published delivery=%q event=push action= topic=%s key=%q target_id=%q result=%s resent=false body=none body_bytes=%d",
		sharedDelivery, topic, "github."+sharedDelivery, targetID, result, bodyBytes)
}

// A publish whose connection closes under it after its first send reached the stream is sent
// again on the connection the bus dials in its place, and the stream answers the resend as a
// duplicate of the copy that first send stored (bus.StoredAck.Resent). The github published line
// reads the stored acknowledgement, so it logs that copy as this delivery's own: result=stored,
// with resent=true beside it (a real NATS server, its replies held by a proxy).
func TestAResendWhoseFirstTryWasStoredLogsStored(t *testing.T) {
	logged := captureLog(t)
	_, uri := testnats.Start(t)
	direct, err := connectOwningStream(t, []string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	proxy := testnats.StartProxy(t, uri)
	reconnecting, err := connectOwningStream(t, []string{proxy.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect through the reply gate: %v", err)
	}
	const topic = "notifications.github.example-org.example-repo.push.branch.main"
	stored := func() uint64 {
		info, err := direct.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: topic})
		if err != nil {
			t.Fatalf("read what the stream holds on %s: %v", topic, err)
		}
		return info.State.Subjects[topic]
	}

	handler := GitHubHandler("s", "@legion", "", reconnecting, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	body := withInstallation(t, githubFixture(t, "push"), 1001)
	before := reconnecting.Connection().Stats().OutMsgs
	proxy.FreezeServerReplies()
	answered := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", sharedDelivery)
		req.Header.Set("X-GitHub-Event", "push")
		req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
		for name, value := range appDelivery("5341240") {
			req.Header.Set(name, value)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		answered <- rec.Code
	}()
	testwait.WithinPolling(t, 5*time.Second, time.Millisecond, "the publish to reach the stream before its answer",
		func() bool { return reconnecting.Connection().Stats().OutMsgs > before && stored() == 1 })
	if err := reconnecting.Connection().ForceReconnect(); err != nil {
		t.Fatalf("force reconnect: %v", err)
	}
	proxy.Restore()
	if code := testwait.Receive(t, "the delivery whose publish was sent again to answer", answered); code != http.StatusOK {
		t.Fatalf("the delivery answered %d, want 200", code)
	}
	want := []string{fmt.Sprintf("github published delivery=%q event=push action= topic=%s key=%q target_id=%q result=stored resent=true body=none body_bytes=%d",
		sharedDelivery, topic, "github."+sharedDelivery, "5341240", len(body))}
	if got := linesStarting(logged.String(), "github published "); !slices.Equal(got, want) {
		t.Fatalf("the resent publish logged\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if n := stored(); n != 1 {
		t.Fatalf("the stream holds %d messages on %s, want the one copy of the publish sent twice", n, topic)
	}
}

// A repository GitHub renamed is published a second time under its former name, through the
// rename publisher the listener publishes every webhook through (ghrename.Publishing), and each of
// the two topics logs its own github published line with its own answer. Here the push was first
// delivered before the rename was configured, so the current name's copy is a duplicate and the
// former name's is stored (a real NATS server).
func TestGitHubPublishedLineNamesEachTopicTheRenamePublisherPublishes(t *testing.T) {
	logged := captureLog(t)
	client := githubStream(t)
	body := withInstallation(t, githubFixture(t, "push"), 1001)
	const (
		current = "notifications.github.example-org.example-repo.push.branch.main"
		former  = "notifications.github.example-org.former-repo.push.branch.main"
	)

	plain := GitHubHandler("s", "@legion", "", ghrename.Publishing(client, ghrename.Renames{}, logging.New("test")), &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	postDelivery(t, plain, "push", sharedDelivery, body, appDelivery("5341240"))
	if got, want := linesStarting(logged.String(), "github published "), []string{publishedLine(current, "5341240", "stored", len(body))}; !slices.Equal(got, want) {
		t.Fatalf("the delivery before the rename logged\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	renames, err := ghrename.Parse("example-org/former-repo=example-org/example-repo")
	if err != nil {
		t.Fatalf("parse the rename: %v", err)
	}
	renamed := GitHubHandler("s", "@legion", "", ghrename.Publishing(client, renames, logging.New("test")), &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	logged.Reset()
	postDelivery(t, renamed, "push", sharedDelivery, body, appDelivery("5341240"))
	want := []string{publishedLine(current, "5341240", "duplicate", len(body)), publishedLine(former, "5341240", "stored", len(body))}
	if got := linesStarting(logged.String(), "github published "); !slices.Equal(got, want) {
		t.Fatalf("the delivery after the rename logged\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := envelopeTopics(githubStreamEnvelopes(t, client)); !slices.Equal(got, []string{current, former}) {
		t.Fatalf("the stream holds %v, want one message on each name", got)
	}
}

// A delivery that carries no X-GitHub-Hook-Installation-Target-ID header (a repository webhook's,
// or one sent by hand) is published as any other, and its github published line names an empty
// target.
func TestAGitHubDeliveryWithNoHookTargetIsPublishedWithAnEmptyTarget(t *testing.T) {
	logged := captureLog(t)
	client := githubStream(t)
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	body := withInstallation(t, githubFixture(t, "push"), 1001)
	postDelivery(t, handler, "push", sharedDelivery, body, nil)
	const topic = "notifications.github.example-org.example-repo.push.branch.main"
	if got, want := linesStarting(logged.String(), "github published "), []string{publishedLine(topic, "", "stored", len(body))}; !slices.Equal(got, want) {
		t.Fatalf("the delivery logged\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := envelopeTopics(githubStreamEnvelopes(t, client)); !slices.Equal(got, []string{topic}) {
		t.Fatalf("the stream holds %v, want the push on %s", got, topic)
	}
}

// capturedLog reads the lines written to the standard logger since the buffer was created or last
// reset. Concurrent writes from other goroutines (such as NATS reconnect callbacks) share the
// embedded logtest.Buffer's mutex; Reset and String are called on the test goroutine alone.
type capturedLog struct {
	logtest.Buffer
	from int
}

// Reset marks the current end of the buffer so String returns only bytes logged after this call.
func (l *capturedLog) Reset() {
	l.from = l.Len()
}

// String returns everything logged since the buffer was created or last Reset.
func (l *capturedLog) String() string {
	return l.Buffer.String()[l.from:]
}

// captureLog sends the standard logger to a synchronized buffer with no date or time until the test
// ends, and answers the buffer.
func captureLog(t *testing.T) *capturedLog {
	t.Helper()
	var logged capturedLog
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	return &logged
}

// linesStarting are the lines of logged that start with prefix, in order.
func linesStarting(logged string, prefix string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.HasPrefix(line, prefix) {
			lines = append(lines, line)
		}
	}
	return lines
}

// logFields splits a log line into its key=value fields as a reader of the listener's log does:
// at spaces outside a double-quoted value, a quoted value's backslash escaping the next byte.
func logFields(line string) []string {
	var fields []string
	var field strings.Builder
	quoted, escaped := false, false
	for _, r := range line {
		switch {
		case escaped:
			escaped = false
		case quoted && r == '\\':
			escaped = true
		case r == '"':
			quoted = !quoted
		case r == ' ' && !quoted:
			fields = append(fields, field.String())
			field.Reset()
			continue
		}
		field.WriteRune(r)
	}
	return append(fields, field.String())
}

// fieldCount is how many of fields have key.
func fieldCount(fields []string, key string) int {
	n := 0
	for _, field := range fields {
		if strings.HasPrefix(field, key+"=") {
			n++
		}
	}
	return n
}

// X-GitHub-Delivery and the two hook-target headers are not covered by the body's signature, so a
// signed body replayed with forged headers chooses their values. The github sender and github
// published lines log each of them quoted (%q), and the key built from the delivery too, so a
// forged value holding a space and an `=` adds no field of its own: a reader of each line finds one
// delivery= and one target_id=, each holding the whole forged value, and one result= on the
// published line alone. The github mention detected line quotes the delivery as well.
func TestAForgedHookTargetHeaderAddsNoFieldToTheGitHubLines(t *testing.T) {
	logged := captureLog(t)
	handler := GitHubHandler("s", "@legion", "", githubStream(t), &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	const (
		forgedDelivery = "d-1 result=stored target_id=5341305"
		forgedType     = "integration result=stored"
		forgedTarget   = "1 result=stored"
	)
	body := withInstallation(t, withComment(githubFixture(t, "issue-comment-pr-created"), "@legion please review"), 1001)
	postDelivery(t, handler, "issue_comment", forgedDelivery, body, map[string]string{
		"X-GitHub-Hook-Installation-Target-Type": forgedType,
		"X-GitHub-Hook-Installation-Target-ID":   forgedTarget,
	})
	published := linesStarting(logged.String(), "github published ")
	senders := linesStarting(logged.String(), "github sender ")
	mentions := linesStarting(logged.String(), "github mention detected ")
	if len(published) == 0 || len(senders) != 1 || len(mentions) != 1 {
		t.Fatalf("logged %d github published, %d github sender and %d github mention detected lines, want some, one and one:\n%s",
			len(published), len(senders), len(mentions), logged.String())
	}
	for _, line := range append(append(slices.Clone(published), senders...), mentions...) {
		fields := logFields(line)
		if n := fieldCount(fields, "delivery"); n != 1 || !slices.Contains(fields, "delivery="+strconv.Quote(forgedDelivery)) {
			t.Errorf("a reader of %q finds %d delivery= fields, want one holding %q whole", line, n, forgedDelivery)
		}
		if strings.HasPrefix(line, "github mention detected ") {
			continue
		}
		if n := fieldCount(fields, "target_id"); n != 1 || !slices.Contains(fields, "target_id="+strconv.Quote(forgedTarget)) {
			t.Errorf("a reader of %q finds %d target_id= fields, want one holding %q whole", line, n, forgedTarget)
		}
		// A published line writes one result= of its own, and a key built from the delivery; the
		// sender line writes neither.
		want := 0
		if strings.HasPrefix(line, "github published ") {
			want = 1
			if n := fieldCount(fields, "key"); n != 1 || !slices.Contains(fields, "key="+strconv.Quote("github."+forgedDelivery)) {
				t.Errorf("a reader of %q finds %d key= fields, want one holding the key whole", line, n)
			}
		}
		if n := fieldCount(fields, "result"); n != want {
			t.Errorf("a reader of %q finds %d result= fields, want %d", line, n, want)
		}
	}
	if fields := logFields(senders[0]); fieldCount(fields, "target_type") != 1 || !slices.Contains(fields, "target_type="+strconv.Quote(forgedType)) {
		t.Errorf("a reader of %q does not find one target_type= holding %q whole", senders[0], forgedType)
	}
}

// The github sender line names the resource whose webhook sent the delivery, from GitHub's
// X-GitHub-Hook-Installation-Target-Type and X-GitHub-Hook-Installation-Target-ID headers: for an
// App's webhook, integration and the App's id, so a read of the listener's log tells which App's
// webhook delivers. A delivery without the headers names neither value, and the line keeps both
// keys. Only a comment or a review writes the line, so a push and a merge group write none.
func TestGitHubSenderLineNamesTheWebhookApp(t *testing.T) {
	logged := captureLog(t)
	post := func(event, delivery string, body []byte, headers map[string]string) []string {
		t.Helper()
		logged.Reset()
		handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s delivery answered %d, want 200; body = %s", event, rec.Code, rec.Body.String())
		}
		return linesStarting(logged.String(), "github sender ")
	}
	comment := []byte(`{
		"action": "created",
		"issue": {"number": 42, "title": "test issue"},
		"comment": {"body": "just a comment", "user": {"login": "octocat"}},
		"sender": {"login": "octocat", "type": "User"},
		"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"}
	}`)

	lines := post("issue_comment", "d-target", comment, appDelivery("5341240"))
	if want := []string{`github sender login=octocat type=User target_type="integration" target_id="5341240" delivery="d-target" event=issue_comment`}; !slices.Equal(lines, want) {
		t.Errorf("lines = %q, want %q", lines, want)
	}
	lines = post("issue_comment", "d-no-target", comment, nil)
	if want := []string{`github sender login=octocat type=User target_type="" target_id="" delivery="d-no-target" event=issue_comment`}; !slices.Equal(lines, want) {
		t.Errorf("lines without the headers = %q, want %q: both target keys with no value", lines, want)
	}
	for _, other := range []struct {
		event string
		body  map[string]any
	}{
		{"push", githubFixture(t, "push")},
		{"merge_group", mergeGroupBody()},
	} {
		if lines := post(other.event, "d-"+other.event, withInstallation(t, other.body, 1001), appDelivery("5341240")); len(lines) != 0 {
			t.Errorf("a %s delivery logged %q, want no github sender line", other.event, lines)
		}
	}
}

// Each publish of a GitHub delivery logs one github published line for each topic it publishes
// on, naming the delivery's GUID, its event and action, the topic, the key, the hook target's id
// and the stream's answer. The second App's copy of one event, under the same GUID, is answered
// as a duplicate on every topic, which is what tells the two Apps' copies of one event apart in
// the listener's log (a real NATS server).
func TestGitHubPublishedLineNamesKeyTargetAndResult(t *testing.T) {
	for _, row := range []struct {
		name, event string
		body        map[string]any
	}{
		{"push", "push", githubFixture(t, "push")},
		{"pull_request", "pull_request", githubFixture(t, "pull-request-opened")},
		{"issue_comment that mentions the trigger", "issue_comment", withComment(githubFixture(t, "issue-comment-pr-created"), "@legion please review")},
		{"check_run of an Actions job", "check_run", githubFixture(t, "check-run-actions-job-without-pr")},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := captureLog(t)
			handler := GitHubHandler("s", "@legion", "", githubStream(t), &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			first := withInstallation(t, row.body, 1001)
			topics := githubTopics(t, row.event, first)
			if len(topics) == 0 {
				t.Fatalf("the listener publishes nothing for this %s body; the row needs an event it publishes", row.event)
			}
			action, _ := row.body["action"].(string)
			want := func(targetID, result string, bodyBytes int) []string {
				var lines []string
				for _, topic := range topics {
					lines = append(lines, fmt.Sprintf("github published delivery=%q event=%s action=%s topic=%s key=%q target_id=%q result=%s resent=false body=none body_bytes=%d",
						sharedDelivery, row.event, action, topic, "github."+sharedDelivery, targetID, result, bodyBytes))
				}
				return lines
			}

			postDelivery(t, handler, row.event, sharedDelivery, first, appDelivery("5341240"))
			if got := linesStarting(logged.String(), "github published "); !slices.Equal(got, want("5341240", "stored", len(first))) {
				t.Fatalf("the first App's delivery logged\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want("5341240", "stored", len(first)), "\n"))
			}
			logged.Reset()
			second := withInstallation(t, row.body, 2002)
			postDelivery(t, handler, row.event, sharedDelivery, second, appDelivery("5341305"))
			if got := linesStarting(logged.String(), "github published "); !slices.Equal(got, want("5341305", "duplicate", len(second))) {
				t.Fatalf("the second App's copy logged\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want("5341305", "duplicate", len(second)), "\n"))
			}
		})
	}
}

// A merge group's github published line names the group as well, after the fields every line has:
// its head and base SHA and ref and the reason GitHub gives for a destroyed group, each quoted
// (%q), so a reader of the listener's log can tie each stored acknowledgement to one group, and a
// base ref holding a `"` and a key-like `=`, which git allows in a ref, is read as one base_ref=
// holding it whole beside the line's one reason=. A group whose checks are requested has no reason,
// and its line writes reason="" rather than dropping the key. A push's line names none of the five
// (a real NATS server).
func TestAMergeGroupsPublishedLineNamesItsHeadBaseAndReason(t *testing.T) {
	logged := captureLog(t)
	handler := GitHubHandler("s", "@legion", "", githubStream(t), &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	destroyed := mergeGroupBody()
	destroyed["action"] = "destroyed"
	destroyed["reason"] = "dequeued"
	keyLikeBase := mergeGroupBody()
	keyLikeBase["action"] = "destroyed"
	keyLikeBase["reason"] = "dequeued"
	keyLikeBase["merge_group"].(map[string]any)["base_ref"] = `refs/heads/x"reason="y`
	for _, row := range []struct {
		delivery, action, reason string
		body                     map[string]any
	}{
		{"d-checks-requested", "checks_requested", "", mergeGroupBody()},
		{"d-destroyed", "destroyed", "dequeued", destroyed},
		{"d-key-like-base-ref", "destroyed", "dequeued", keyLikeBase},
	} {
		logged.Reset()
		body := withInstallation(t, row.body, 1001)
		topics := githubTopics(t, "merge_group", body)
		postDelivery(t, handler, "merge_group", row.delivery, body, appDelivery("5341240"))
		lines := linesStarting(logged.String(), "github published ")
		if len(topics) == 0 || len(lines) != len(topics) {
			t.Fatalf("the %s merge group logged %d github published lines for the %d topics %v, want one for each:\n%s",
				row.action, len(lines), len(topics), topics, logged.String())
		}
		group := row.body["merge_group"].(map[string]any)
		for i, line := range lines {
			fields := logFields(line)
			// The fields every line has, then the group's five, in the order the line writes them.
			want := []string{
				"delivery=" + strconv.Quote(row.delivery), "event=merge_group", "action=" + row.action, "topic=" + topics[i],
				"key=" + strconv.Quote("github."+row.delivery), "target_id=" + strconv.Quote("5341240"), "result=stored", "resent=false",
				"head_sha=" + strconv.Quote(group["head_sha"].(string)), "head_ref=" + strconv.Quote(group["head_ref"].(string)),
				"base_sha=" + strconv.Quote(group["base_sha"].(string)), "base_ref=" + strconv.Quote(group["base_ref"].(string)),
				"reason=" + strconv.Quote(row.reason),
			}
			last := -1
			for _, field := range want {
				key, _, _ := strings.Cut(field, "=")
				at := slices.Index(fields, field)
				if n := fieldCount(fields, key); n != 1 || at < 0 {
					t.Errorf("a reader of %q finds %d %s= fields, want one holding %s", line, n, key, field)
				} else if at < last {
					t.Errorf("a reader of %q finds %s before a field the line writes ahead of it", line, field)
				}
				last = at
			}
		}
	}

	logged.Reset()
	postDelivery(t, handler, "push", sharedDelivery, withInstallation(t, githubFixture(t, "push"), 1001), appDelivery("5341240"))
	lines := linesStarting(logged.String(), "github published ")
	if len(lines) == 0 {
		t.Fatalf("the push logged no github published line:\n%s", logged.String())
	}
	for _, line := range lines {
		fields := logFields(line)
		for _, key := range []string{"head_sha", "head_ref", "base_sha", "base_ref", "reason"} {
			if n := fieldCount(fields, key); n != 0 {
				t.Errorf("a reader of the push's line %q finds %d %s= fields, want none", line, n, key)
			}
		}
	}
}

func TestGitHubDeliveryIdentityIncludesHeadAndParent(t *testing.T) {
	const head = "ec26c3e57ca3a959ca5aad62de7213c562f8c821"
	for _, tc := range []struct {
		event, fixture, head, parent string
	}{
		{"pull_request", "recorded/pull_request-opened", head, ""},
		{"pull_request_review", "recorded/pull_request_review-submitted", head, "2"},
		{"pull_request_review_comment", "recorded/pull_request_review_comment-created", head, "2"},
		{"issue_comment", "recorded/issue_comment-created", "", "1"},
		{"issues", "recorded/issues-edited", "", ""},
		{"check_run", "recorded/check_run-completed", head, ""},
		{"check_suite", "recorded/check_suite-completed", head, ""},
		{"merge_group", "recorded/merge_group-checks_requested", "2ffea6db159f6b6c47a24e778fb9ef40cf6b1c7d", ""},
		{"push", "recorded/push", "", ""},
		{"push", "push", "5555555555555555555555555555555555555555", ""},
		{"workflow_run", "recorded/workflow_run-completed", "3484a3fb816e0859fd6e1cea078d76385ff50625", ""},
		{"workflow_job", "recorded/workflow_job-completed", "3484a3fb816e0859fd6e1cea078d76385ff50625", ""},
		{"status", "status-example", "6113728f27ae82c7b1a177c8d03f9e96e0adf246", ""},
		{"repository", "repository-example", "", ""},
		{"sub_issues", "sub-issues-added", "", ""},
	} {
		t.Run(tc.event, func(t *testing.T) {
			logged := captureLog(t)
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			body := githubFixture(t, tc.fixture)
			if tc.event == "pull_request_review" || tc.event == "pull_request_review_comment" {
				setIdentityTestField(body, []string{"pull_request", "head", "sha"}, "a-different-pull-request-head")
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			postDelivery(t, handler, tc.event, "identity", raw, appDelivery("101"))
			lines := linesStarting(logged.String(), "github delivery identity ")
			want := fmt.Sprintf(" head_sha=%q parent=%q", tc.head, tc.parent)
			if len(lines) != 1 || !strings.Contains(lines[0], want) {
				t.Fatalf("identity lines = %q; want fields %s", lines, want)
			}
		})
	}
}

// A push that deletes a branch or a tag names GitHub's zero commit as its after: 40 zeros in a
// SHA-1 repository and 64 in a SHA-256 one. Either names no head, so the delivery's identity line
// names none, while a SHA-256 repository's push to a commit names that commit whole. The lengths
// are written here rather than read from commitid's table, so a table that drops a format fails
// here.
func TestAPushThatDeletesABranchOfASHA256RepositoryIsADeletion(t *testing.T) {
	for _, c := range []struct{ name, after, head string }{
		{"40 zeros", strings.Repeat("0", 40), ""},
		{"64 zeros", strings.Repeat("0", 64), ""},
		{"a SHA-256 commit", strings.Repeat("c7", 32), strings.Repeat("c7", 32)},
	} {
		t.Run(c.name, func(t *testing.T) {
			logged := captureLog(t)
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			body := githubFixture(t, "recorded/push")
			body["before"] = strings.Repeat("6", len(c.after))
			body["after"] = c.after
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			postDelivery(t, handler, "push", "deletion", raw, appDelivery("101"))
			lines := linesStarting(logged.String(), "github delivery identity ")
			if want := fmt.Sprintf(" head_sha=%q parent=%q", c.head, ""); len(lines) != 1 || !strings.Contains(lines[0], want) {
				t.Fatalf("the identity lines of a push whose after is %s = %q; want fields%s", c.name, lines, want)
			}
		})
	}
}

func TestGitHubDeliveryIdentity(t *testing.T) {
	type identityCase struct {
		name, event, action         string
		body                        func() map[string]any
		objectPath, keyPath         []string
		object, otherObject         any
		key, otherKey               any
		wantObject, wantOtherObject string
		wantKey, wantOtherKey       string
		ci                          bool
	}
	fixture := func(name string) func() map[string]any {
		return func() map[string]any { return githubFixture(t, name) }
	}
	rows := []identityCase{
		{name: "pull request", event: "pull_request", action: "opened", body: fixture("pull-request-opened"),
			objectPath: []string{"pull_request", "number"}, object: 42, otherObject: 43, wantObject: "42", wantOtherObject: "43",
			keyPath: []string{"pull_request", "updated_at"}, key: "2026-09-07T03:00:00Z", otherKey: "2026-09-07T03:01:00Z", wantKey: "2026-09-07T03:00:00Z", wantOtherKey: "2026-09-07T03:01:00Z"},
		{name: "check run recorded as CI", event: "check_run", action: "completed", body: fixture("check-run-first"), ci: true,
			objectPath: []string{"check_run", "id"}, object: 2001, otherObject: 2002, wantObject: "2001", wantOtherObject: "2002",
			keyPath: []string{"check_run", "status"}, key: "completed", otherKey: "in_progress", wantKey: "completed:success", wantOtherKey: "in_progress:success"},
		{name: "check suite recorded as CI", event: "check_suite", action: "completed", body: func() map[string]any {
			body := githubFixture(t, "check-suite-first")
			setIdentityTestField(body, []string{"check_suite", "app", "id"}, 15368)
			return body
		}, ci: true,
			objectPath: []string{"check_suite", "id"}, object: 1001, otherObject: 1002, wantObject: "1001", wantOtherObject: "1002",
			keyPath: []string{"check_suite", "status"}, key: "completed", otherKey: "in_progress", wantKey: "completed:success", wantOtherKey: "in_progress:success"},
		{name: "merge group", event: "merge_group", action: "checks_requested", body: mergeGroupBody,
			objectPath: []string{"merge_group", "head_sha"}, object: "2222222222222222222222222222222222222222", otherObject: "3333333333333333333333333333333333333333", wantObject: "2222222222222222222222222222222222222222", wantOtherObject: "3333333333333333333333333333333333333333",
			keyPath: []string{"merge_group", "head_sha"}, key: "2222222222222222222222222222222222222222", otherKey: "3333333333333333333333333333333333333333", wantKey: "2222222222222222222222222222222222222222", wantOtherKey: "3333333333333333333333333333333333333333"},
		{name: "push", event: "push", body: fixture("push"),
			objectPath: []string{"ref"}, object: "refs/heads/main", otherObject: "refs/heads/feature", wantObject: "refs/heads/main", wantOtherObject: "refs/heads/feature",
			keyPath: []string{"after"}, key: "5555555555555555555555555555555555555555", otherKey: "6666666666666666666666666666666666666666", wantKey: "5555555555555555555555555555555555555555", wantOtherKey: "6666666666666666666666666666666666666666"},
		{name: "issue comment", event: "issue_comment", action: "created", body: fixture("issue-comment-created"),
			objectPath: []string{"comment", "id"}, object: 901, otherObject: 902, wantObject: "901", wantOtherObject: "902",
			keyPath: []string{"comment", "updated_at"}, key: "2026-09-07T03:00:00Z", otherKey: "2026-09-07T03:01:00Z", wantKey: "2026-09-07T03:00:00Z", wantOtherKey: "2026-09-07T03:01:00Z"},
		{name: "review comment", event: "pull_request_review_comment", action: "created", body: fixture("pull-request-review-comment-created"),
			objectPath: []string{"comment", "id"}, object: 801, otherObject: 802, wantObject: "801", wantOtherObject: "802",
			keyPath: []string{"comment", "updated_at"}, key: "2026-09-07T03:00:00Z", otherKey: "2026-09-07T03:01:00Z", wantKey: "2026-09-07T03:00:00Z", wantOtherKey: "2026-09-07T03:01:00Z"},
		{name: "issue", event: "issues", action: "labeled", body: func() map[string]any {
			return map[string]any{"action": "labeled", "issue": map[string]any{"number": 7, "title": "Widget", "user": map[string]any{"login": "octocat"}}, "label": map[string]any{"id": 11, "name": "bug"}, "repository": githubRepository(), "sender": map[string]any{"login": "octocat", "type": "User"}}
		}, objectPath: []string{"issue", "number"}, object: 7, otherObject: 8, wantObject: "7", wantOtherObject: "8",
			keyPath: []string{"issue", "updated_at"}, key: "2026-09-07T03:00:00Z", otherKey: "2026-09-07T03:01:00Z", wantKey: "2026-09-07T03:00:00Z", wantOtherKey: "2026-09-07T03:01:00Z"},
		{name: "sub issue", event: "sub_issues", action: "sub_issue_added", body: fixture("sub-issues-added"),
			objectPath: []string{"parent_issue_id"}, object: 3216548790, otherObject: 3216548791, wantObject: "3216548790", wantOtherObject: "3216548791",
			keyPath: []string{"sub_issue_id"}, key: 3216548890, otherKey: 3216548891, wantKey: "3216548890", wantOtherKey: "3216548891"},
		{name: "workflow run", event: "workflow_run", action: "completed", body: fixture("workflow-run-completed"),
			objectPath: []string{"workflow_run", "id"}, object: 40203304600, otherObject: 40203304601, wantObject: "40203304600", wantOtherObject: "40203304601",
			keyPath: []string{"workflow_run", "updated_at"}, key: "2026-10-25T15:06:28Z", otherKey: "2026-10-25T15:07:28Z", wantKey: "2026-10-25T15:06:28Z", wantOtherKey: "2026-10-25T15:07:28Z"},
		{name: "repository", event: "repository", action: "edited", body: func() map[string]any {
			return map[string]any{"action": "edited", "repository": githubRepository(), "sender": map[string]any{"login": "octocat", "type": "User"}}
		}, objectPath: []string{"repository", "id"}, object: 401, otherObject: 402, wantObject: "401", wantOtherObject: "402",
			keyPath: []string{"repository", "updated_at"}, key: "2026-09-07T03:00:00Z", otherKey: "2026-09-07T03:01:00Z", wantKey: "2026-09-07T03:00:00Z", wantOtherKey: "2026-09-07T03:01:00Z"},
		{name: "installation", event: "installation", action: "created", body: func() map[string]any {
			return map[string]any{"action": "created", "installation": map[string]any{}, "repository": githubRepository(), "sender": map[string]any{"login": "octocat", "type": "User"}}
		}, objectPath: []string{"installation", "id"}, object: 501, otherObject: 502, wantObject: "501", wantOtherObject: "502",
			keyPath: []string{"installation", "updated_at"}, key: "2026-09-07T03:00:00Z", otherKey: "2026-09-07T03:01:00Z", wantKey: "2026-09-07T03:00:00Z", wantOtherKey: "2026-09-07T03:01:00Z"},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			logged := captureLog(t)
			publisher, recorder := &mockPublisher{}, &mockRecorder{}
			handler := GitHubHandler("s", "@legion", "", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			deliver := func(guid, target string, object, key any, wantObject, wantKey string) {
				t.Helper()
				body := row.body()
				setIdentityTestField(body, row.objectPath, object)
				setIdentityTestField(body, row.keyPath, key)
				logged.Reset()
				if row.event != "installation" {
					body["installation"] = map[string]any{"id": 123}
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				postDelivery(t, handler, row.event, guid, raw, appDelivery(target))
				want := fmt.Sprintf("github delivery identity delivery=%q event=%q action=%q repository=%q object_id=%q change_key=%q target_id=%q",
					guid, row.event, row.action, "example-org/example-repo", wantObject, wantKey, target)
				if row.event == "workflow_run" {
					want = fmt.Sprintf("github delivery identity delivery=%q event=%q action=%q repository=%q object_id=%q change_key=%q target_id=%q",
						guid, row.event, row.action, "sjawhar/legion", wantObject, wantKey, target)
				}
				lines := linesStarting(logged.String(), "github delivery identity ")
				if len(lines) != 1 || !strings.HasPrefix(lines[0], want+" payload_digest=") {
					t.Errorf("identity lines = %q; want exactly %q", lines, want)
				}
			}
			deliver("delivery-one", "101", row.object, row.key, row.wantObject, row.wantKey)
			deliver("delivery-copy", "202", row.object, row.key, row.wantObject, row.wantKey)
			deliver("delivery \"quoted\"", "app id=\"202\"", row.object, row.key, row.wantObject, row.wantKey)
			if row.ci && (len(recorder.calls)+len(recorder.suiteCalls) == 0 || len(publisher.published) != 0) {
				t.Fatal("fixture did not take the CI recording early-return path")
			}
			if row.event == "merge_group" {
				deliver("delivery-two", "202", row.otherObject, row.otherKey, row.wantOtherObject, row.wantOtherKey)
			} else {
				deliver("delivery-two", "202", row.otherObject, row.key, row.wantOtherObject, row.wantKey)
				deliver("delivery-three", "202", row.object, row.otherKey, row.wantObject, row.wantOtherKey)
			}
		})
	}
}

func setIdentityTestField(body map[string]any, path []string, value any) {
	for _, key := range path[:len(path)-1] {
		body = body[key].(map[string]any)
	}
	if value == nil {
		delete(body, path[len(path)-1])
		return
	}
	body[path[len(path)-1]] = value
}

func TestGitHubDeliveryIdentityCompositeAndMissingFields(t *testing.T) {
	review := func() map[string]any { return githubFixture(t, "pull-request-review-submitted") }
	status := func() map[string]any {
		return map[string]any{
			"id": 1234, "sha": "abc123", "context": "ci/build", "state": "success",
			"repository": githubRepository(), "sender": map[string]any{"login": "octocat", "type": "User"},
		}
	}
	pullRequest := func() map[string]any { return githubFixture(t, "pull-request-opened") }
	tests := []struct {
		name, event, action, repository, object, key string
		body                                         func() map[string]any
		path                                         []string
		value                                        any
	}{
		{name: "review", event: "pull_request_review", action: "submitted", repository: "example-org/example-repo", object: "555000111", key: "approved:2026-09-10T00:12:00Z", body: review},
		{name: "review state changes", event: "pull_request_review", action: "submitted", repository: "example-org/example-repo", object: "555000111", key: "changes_requested:2026-09-10T00:12:00Z", body: review, path: []string{"review", "state"}, value: "changes_requested"},
		{name: "review time changes", event: "pull_request_review", action: "submitted", repository: "example-org/example-repo", object: "555000111", key: "approved:2026-09-10T00:13:00Z", body: review, path: []string{"review", "submitted_at"}, value: "2026-09-10T00:13:00Z"},
		{name: "review missing state", event: "pull_request_review", action: "submitted", repository: "example-org/example-repo", object: "555000111", body: review, path: []string{"review", "state"}},
		{name: "review missing time", event: "pull_request_review", action: "submitted", repository: "example-org/example-repo", object: "555000111", body: review, path: []string{"review", "submitted_at"}},
		{name: "status", event: "status", repository: "example-org/example-repo", object: "1234", key: "abc123:ci/build:success", body: status},
		{name: "status context changes", event: "status", repository: "example-org/example-repo", object: "1234", key: "abc123:ci/test:success", body: status, path: []string{"context"}, value: "ci/test"},
		{name: "status state changes", event: "status", repository: "example-org/example-repo", object: "1234", key: "abc123:ci/build:failure", body: status, path: []string{"state"}, value: "failure"},
		{name: "status sha changes", event: "status", repository: "example-org/example-repo", object: "1234", key: "def456:ci/build:success", body: status, path: []string{"sha"}, value: "def456"},
		{name: "status missing context", event: "status", repository: "example-org/example-repo", object: "1234", body: status, path: []string{"context"}},
		{name: "status missing id", event: "status", repository: "example-org/example-repo", key: "abc123:ci/build:success", body: status, path: []string{"id"}},
		{name: "pull request missing timestamp", event: "pull_request", action: "opened", repository: "example-org/example-repo", object: "42", body: pullRequest, path: []string{"pull_request", "updated_at"}},
		{name: "pull request missing number", event: "pull_request", action: "opened", repository: "example-org/example-repo", key: "2026-09-07T03:00:00Z", body: pullRequest, path: []string{"pull_request", "number"}},
		{name: "missing repository full name", event: "pull_request", action: "opened", object: "42", key: "2026-09-07T03:00:00Z", body: pullRequest, path: []string{"repository", "full_name"}},
		{name: "check run missing id", event: "check_run", action: "completed", repository: "example-org/example-repo", key: "completed:success", body: func() map[string]any {
			return githubFixture(t, "check-run-first")
		}, path: []string{"check_run", "id"}},
		{name: "check run missing status", event: "check_run", action: "completed", repository: "example-org/example-repo", object: "2001", body: func() map[string]any {
			return githubFixture(t, "check-run-first")
		}, path: []string{"check_run", "status"}},
		{name: "check run conclusion changes", event: "check_run", action: "completed", repository: "example-org/example-repo", object: "2001", key: "completed:failure", body: func() map[string]any {
			return githubFixture(t, "check-run-first")
		}, path: []string{"check_run", "conclusion"}, value: "failure"},
		{name: "check run missing conclusion", event: "check_run", action: "completed", repository: "example-org/example-repo", object: "2001", key: "completed:", body: func() map[string]any {
			return githubFixture(t, "check-run-first")
		}, path: []string{"check_run", "conclusion"}},
		{name: "workflow job missing id", event: "workflow_job", action: "completed", repository: "scrubbed-login-2/Hello-World", key: "completed:success", body: func() map[string]any {
			return githubFixture(t, "recorded/workflow_job-completed")
		}, path: []string{"workflow_job", "id"}},
		{name: "workflow job missing status", event: "workflow_job", action: "completed", repository: "scrubbed-login-2/Hello-World", object: "1000001", body: func() map[string]any {
			return githubFixture(t, "recorded/workflow_job-completed")
		}, path: []string{"workflow_job", "status"}},
		{name: "workflow job conclusion changes", event: "workflow_job", action: "completed", repository: "scrubbed-login-2/Hello-World", object: "1000001", key: "completed:failure", body: func() map[string]any {
			return githubFixture(t, "recorded/workflow_job-completed")
		}, path: []string{"workflow_job", "conclusion"}, value: "failure"},
		{name: "push missing after", event: "push", repository: "example-org/example-repo", object: "refs/heads/main", body: func() map[string]any {
			return githubFixture(t, "push")
		}, path: []string{"after"}},
		{name: "installation without repository", event: "installation", action: "created", object: "501", key: "2026-09-07T03:00:00Z", body: func() map[string]any {
			return map[string]any{"action": "created", "installation": map[string]any{"id": 501, "updated_at": "2026-09-07T03:00:00Z"}}
		}},
		{name: "unrecognized event", event: "unknown_event", repository: "example-org/example-repo", body: func() map[string]any {
			return map[string]any{"repository": githubRepository()}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			body := tc.body()
			if len(tc.path) != 0 {
				setIdentityTestField(body, tc.path, tc.value)
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			postDelivery(t, handler, tc.event, "delivery-with-missing-field", raw, appDelivery("101"))
			want := fmt.Sprintf("github delivery identity delivery=%q event=%q action=%q repository=%q object_id=%q change_key=%q target_id=%q",
				"delivery-with-missing-field", tc.event, tc.action, tc.repository, tc.object, tc.key, "101")
			lines := linesStarting(logged.String(), "github delivery identity ")
			if len(lines) != 1 || !strings.HasPrefix(lines[0], want+" payload_digest=") {
				t.Errorf("identity lines = %q; want exactly %q", lines, want)
			}
		})
	}
}

// Each of GitHub's four documented workflow_job examples, one for each action, logs the job's id
// as its object_id and the job's status and conclusion as its change_key, as a check run's
// delivery does, so each one's identity is complete.
func TestEachWorkflowJobDeliveryLogsTheJobsIDAndStatus(t *testing.T) {
	for _, tc := range []struct{ action, repository, key string }{
		{"queued", "scrubbed-login-2/Hello-World", "queued:"},
		{"waiting", "scrubbed-login-1/elastic-machines-testing", "waiting:"},
		{"in_progress", "scrubbed-login-2/Hello-World", "in_progress:"},
		{"completed", "scrubbed-login-2/Hello-World", "completed:success"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			logged := captureLog(t)
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			postDelivery(t, handler, "workflow_job", "job-delivery", recordedJob(t, tc.action), appDelivery("101"))
			want := fmt.Sprintf("github delivery identity delivery=%q event=%q action=%q repository=%q object_id=%q change_key=%q target_id=%q",
				"job-delivery", "workflow_job", tc.action, tc.repository, "1000001", tc.key, "101")
			lines := linesStarting(logged.String(), "github delivery identity ")
			if len(lines) != 1 || !strings.HasPrefix(lines[0], want+" payload_digest=") {
				t.Errorf("identity lines = %q; want exactly %q", lines, want)
			}
		})
	}
}

// GitHub can deliver a job that targets an environment queued twice, before and after its waiting
// delivery, with bodies that differ only in the deployment's updated_at
// (https://github.com/CloudSnorkel/cdk-github-runners/issues/380#issuecomment-1618902850), so
// the two log two change keys: a reader that pairs two Apps' copies of each delivery by these
// fields can pair each queued delivery with its own copy. The deployment, and the job's status
// of waiting under the action queued, are GitHub's documented queued example's, with its id,
// environment and times (octokit/webhooks'
// payload-examples/api.github.com/workflow_job/queued.with-deployment.payload.json), so the key
// is read from the job's status, not from the action.
func TestTheTwoQueuedDeliveriesOfAJobWithADeploymentHaveTwoChangeKeys(t *testing.T) {
	logged := captureLog(t)
	handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	for _, tc := range []struct{ delivery, updated string }{
		{"first-queued", "2023-04-19T21:12:12Z"},
		{"second-queued", "2023-04-19T21:12:14Z"},
	} {
		logged.Reset()
		body := githubFixture(t, "recorded/workflow_job-queued")
		setIdentityTestField(body, []string{"workflow_job", "status"}, "waiting")
		body["deployment"] = map[string]any{"id": 875096709, "environment": "Test", "created_at": "2023-04-19T21:12:12Z", "updated_at": tc.updated}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		postDelivery(t, handler, "workflow_job", tc.delivery, raw, appDelivery("101"))
		want := fmt.Sprintf("github delivery identity delivery=%q event=%q action=%q repository=%q object_id=%q change_key=%q target_id=%q",
			tc.delivery, "workflow_job", "queued", "scrubbed-login-2/Hello-World", "1000001", "waiting::"+tc.updated, "101")
		lines := linesStarting(logged.String(), "github delivery identity ")
		if len(lines) != 1 || !strings.HasPrefix(lines[0], want+" payload_digest=") {
			t.Errorf("identity lines = %q; want exactly %q", lines, want)
		}
	}
}

func TestGitHubDeliveryIdentityRequiresVerifiedJSON(t *testing.T) {
	logged := captureLog(t)
	handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	tests := []struct {
		name, body, signature string
		status                int
	}{
		{name: "bad signature", body: `{"action":"opened"}`, signature: "sha256=wrong", status: http.StatusUnauthorized},
		{name: "invalid JSON", body: `{`, signature: githubSign("s", []byte(`{`)), status: http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logged.Reset()
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(tc.body))
			req.Header.Set("X-GitHub-Delivery", "rejected")
			req.Header.Set("X-GitHub-Event", "pull_request")
			req.Header.Set("X-Hub-Signature-256", tc.signature)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Errorf("status = %d, want %d", rec.Code, tc.status)
			}
			if lines := linesStarting(logged.String(), "github delivery identity "); len(lines) != 0 {
				t.Errorf("rejected delivery logged identity: %q", lines)
			}
		})
	}
}

func TestGitHubDeliveryDigestMatchesPayloadBeyondInstallation(t *testing.T) {
	for _, tc := range []struct {
		event, fixture string
		path           []string
		first, second  string
	}{
		{"check_run", "recorded/check_run-completed", []string{"check_run", "conclusion"}, "failure", "neutral"},
		{"check_suite", "recorded/check_suite-completed", []string{"check_suite", "conclusion"}, "failure", "neutral"},
		{"issues", "recorded/issues-edited", []string{"issue", "updated_at"}, "2025-01-01T00:00:00Z", "2025-01-02T00:00:00Z"},
		{"issue_comment", "recorded/issue_comment-created", []string{"comment", "updated_at"}, "2025-01-01T00:00:00Z", "2025-01-02T00:00:00Z"},
		{"merge_group", "recorded/merge_group-checks_requested", []string{"merge_group", "head_sha"}, "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"},
		{"pull_request", "recorded/pull_request-opened", []string{"pull_request", "updated_at"}, "2025-01-01T00:00:00Z", "2025-01-02T00:00:00Z"},
		{"pull_request_review", "recorded/pull_request_review-submitted", []string{"review", "state"}, "approved", "changes_requested"},
		{"pull_request_review_comment", "recorded/pull_request_review_comment-created", []string{"comment", "updated_at"}, "2025-01-01T00:00:00Z", "2025-01-02T00:00:00Z"},
		{"push", "recorded/push", []string{"after"}, "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"},
		{"repository", "repository-example", []string{"repository", "updated_at"}, "2025-01-01T00:00:00Z", "2025-01-02T00:00:00Z"},
		{"status", "status-example", []string{"state"}, "failure", "error"},
		{"workflow_run", "recorded/workflow_run-completed", []string{"workflow_run", "updated_at"}, "2025-01-01T00:00:00Z", "2025-01-02T00:00:00Z"},
	} {
		t.Run(tc.event, func(t *testing.T) {
			logged := captureLog(t)
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			body := githubFixture(t, tc.fixture)
			deliver := func(delivery, target string, installation int) (string, []string, map[string]string) {
				t.Helper()
				logged.Reset()
				postDelivery(t, handler, tc.event, delivery, withInstallation(t, body, installation), appDelivery(target))
				lines := linesStarting(logged.String(), "github delivery identity ")
				if len(lines) != 1 {
					t.Fatalf("identity lines: %q", lines)
				}
				var digest string
				var tuple []string
				var members map[string]string
				for _, field := range logFields(lines[0]) {
					if value, ok := strings.CutPrefix(field, "payload_digest="); ok {
						var err error
						digest, err = strconv.Unquote(value)
						if err != nil {
							t.Fatal(err)
						}
					}
					if value, ok := strings.CutPrefix(field, "member_digests="); ok {
						members = memberDigests(t, value)
					}
					for _, key := range []string{"event=", "action=", "repository=", "object_id=", "change_key="} {
						if strings.HasPrefix(field, key) {
							tuple = append(tuple, field)
						}
					}
				}
				decoded, err := hex.DecodeString(digest)
				if err != nil || len(decoded) != sha256.Size || strings.ToLower(digest) != digest || len(tuple) != 5 {
					t.Fatalf("invalid digest or tuple: %q %q", digest, tuple)
				}
				want := slices.DeleteFunc(slices.Sorted(maps.Keys(body)), func(name string) bool { return name == "installation" })
				if got := slices.Sorted(maps.Keys(members)); len(got) == 0 || !slices.Equal(got, want) {
					t.Fatalf("member digests name %q, want every top-level member but installation %q", got, want)
				}
				return digest, tuple, members
			}
			first, tuple, firstMembers := deliver("one", "101", 1001)
			copyDigest, copyTuple, copyMembers := deliver("copy", "202", 2002)
			if copyDigest != first || !slices.Equal(tuple, copyTuple) || !maps.Equal(firstMembers, copyMembers) {
				t.Fatalf("App copies differ: %s %q %q vs %s %q %q", first, tuple, firstMembers, copyDigest, copyTuple, copyMembers)
			}
			setIdentityTestField(body, tc.path, tc.first)
			changed, _, changedMembers := deliver("two", "202", 2002)
			setIdentityTestField(body, tc.path, tc.second)
			changedAgain, _, _ := deliver("three", "202", 2002)
			if first == changed || first == changedAgain || changed == changedAgain {
				t.Fatalf("distinct changes share a digest: %s %s %s", first, changed, changedAgain)
			}
			var differ []string
			for name := range firstMembers {
				if firstMembers[name] != changedMembers[name] {
					differ = append(differ, name)
				}
			}
			if len(firstMembers) != len(changedMembers) || !slices.Equal(differ, tc.path[:1]) {
				t.Fatalf("a change of %q changed the members %q (%q to %q), want only %q", tc.path, differ, firstMembers, changedMembers, tc.path[0])
			}
			if tc.event == "pull_request" {
				setIdentityTestField(body, []string{"pull_request", "title"}, "a different edit")
				edited, _, _ := deliver("four", "202", 2002)
				if edited == changedAgain {
					t.Fatal("a different edit with the same timestamp had the same digest")
				}
			}
		})
	}
}

func TestGitHubRecordedLinesFollowSuccessfulCIStores(t *testing.T) {
	for _, event := range []string{"check_run", "check_suite"} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/fail=%t", event, fail), func(t *testing.T) {
				logged := captureLog(t)
				recorder := &mockRecorder{}
				if fail {
					recorder.err = fmt.Errorf("store unavailable")
					recorder.suiteErr = recorder.err
				}
				body := githubFixture(t, "recorded/"+event+"-completed")
				object := body[event].(map[string]any)
				object["pull_requests"] = []any{map[string]any{"number": 2}, map[string]any{"number": 3}}
				if event == "check_suite" {
					object["app"].(map[string]any)["id"] = 15368
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
				req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(raw))
				req.Header.Set("X-GitHub-Delivery", "ci-delivery")
				req.Header.Set("X-GitHub-Event", event)
				req.Header.Set("X-GitHub-Hook-Installation-Target-ID", "101")
				req.Header.Set("X-Hub-Signature-256", githubSign("s", raw))
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				lines := linesStarting(logged.String(), "github recorded ")
				if fail {
					if response.Code != http.StatusServiceUnavailable || len(lines) != 0 {
						t.Fatalf("failed store: status=%d recorded=%q", response.Code, lines)
					}
					return
				}
				want := fmt.Sprintf("github recorded delivery=%q target_id=%q kind=%q repository=%q object_id=%q head_sha=%q status=%q conclusion=%q",
					"ci-delivery", "101", event, "scrubbed-login-2/Hello-World", "1000001",
					"ec26c3e57ca3a959ca5aad62de7213c562f8c821", "completed", "success")
				if response.Code != http.StatusOK || len(lines) != 2 || lines[0] != want || lines[1] != want {
					t.Fatalf("successful stores: status=%d recorded=%q, want two %q", response.Code, lines, want)
				}
			})
		}
	}
}

type failNthCIRecorder struct {
	calls, failAt int
}

func (r *failNthCIRecorder) Record(_ context.Context, _ contracts.CIObservation) error {
	r.calls++
	if r.calls == r.failAt {
		return fmt.Errorf("store unavailable")
	}
	return nil
}

func (r *failNthCIRecorder) RecordSuite(ctx context.Context, o contracts.CIObservation) error {
	return r.Record(ctx, o)
}

func (r *failNthCIRecorder) RecordHeld(context.Context, contracts.CIObservation) ([]contracts.CIHead, error) {
	return nil, nil
}

func TestGitHubCIOutcomeCountsOnlySuccessfulStores(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		prs, failAt, success int
	}{
		{"one", 1, 0, 1},
		{"several", 3, 0, 3},
		{"failure after one", 3, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			recorder := &failNthCIRecorder{failAt: tc.failAt}
			body := githubFixture(t, "recorded/check_run-completed")
			prs := make([]any, tc.prs)
			for i := range prs {
				prs[i] = map[string]any{"number": i + 1}
			}
			body["check_run"].(map[string]any)["pull_requests"] = prs
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(raw))
			req.Header.Set("X-GitHub-Delivery", "counted")
			req.Header.Set("X-GitHub-Event", "check_run")
			req.Header.Set("X-GitHub-Hook-Installation-Target-ID", "202")
			req.Header.Set("X-Hub-Signature-256", githubSign("s", raw))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			lines := linesStarting(logged.String(), "github recorded ")
			if len(lines) != tc.success {
				t.Fatalf("record lines = %d, want %d: %q", len(lines), tc.success, lines)
			}
			outcomes := linesStarting(logged.String(), "github delivery outcome ")
			if tc.failAt != 0 {
				if response.Code != http.StatusServiceUnavailable || len(outcomes) != 0 {
					t.Fatalf("failed store: status=%d outcomes=%q", response.Code, outcomes)
				}
				return
			}
			want := fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q records=%d", "counted", "202", "ci-recorded", tc.success)
			if response.Code != http.StatusOK || len(outcomes) != 1 || outcomes[0] != want {
				t.Fatalf("status=%d outcomes=%q, want %q", response.Code, outcomes, want)
			}
		})
	}
}

// A delivery's outcome line follows what the route did with it. A failed delivery logs no outcome,
// which agent-infra's webhook overlap reader (legion/checks/webhook-overlap.py) takes as an attempt
// that failed; its failure line names the delivery, its event and, for a publish, the topic that
// failed instead.
func TestGitHubDeliveryOutcomeFollowsProcessing(t *testing.T) {
	for _, tc := range []struct {
		name, event, fixture, effect, failure           string
		publisherError, recorderError, untrustedVerdict bool
	}{
		{name: "published", event: "push", fixture: "push", effect: "published"},
		{name: "CI recorded", event: "check_run", fixture: "check-run-first", effect: "ci-recorded"},
		{name: "ignored", event: "unknown", fixture: "push", effect: "ignored"},
		{name: "CI ignored", event: "check_run", fixture: "check-run-first", effect: "ignored", untrustedVerdict: true},
		{name: "publish failed", event: "push", fixture: "push", publisherError: true,
			failure: `github publish failed: refused delivery="outcome-delivery" event="push" topic=notifications.github.example-org.example-repo.push.branch.main`},
		{name: "CI failed", event: "check_run", fixture: "check-run-first", recorderError: true,
			failure: `github ci record failed: refused delivery="outcome-delivery" event="check_run"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			publisher, recorder := &mockPublisher{}, &mockRecorder{}
			if tc.publisherError {
				publisher.err = fmt.Errorf("refused")
			}
			if tc.recorderError {
				recorder.err = fmt.Errorf("refused")
			}
			verdictAppID := ""
			fixture := githubFixture(t, tc.fixture)
			if tc.untrustedVerdict {
				verdictAppID = "5341240"
				setIdentityTestField(fixture, []string{"check_run", "name"}, "tester")
			}
			handler := GitHubHandler("s", "@legion", verdictAppID, publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			body, err := json.Marshal(fixture)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
			req.Header.Set("X-GitHub-Delivery", "outcome-delivery")
			req.Header.Set("X-GitHub-Event", tc.event)
			req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
			req.Header.Set("X-GitHub-Hook-Installation-Target-ID", "101")
			handler.ServeHTTP(httptest.NewRecorder(), req)
			if tc.untrustedVerdict && (len(recorder.calls) != 0 || len(recorder.suiteCalls) != 0 || len(publisher.published) != 0 || !strings.Contains(logged.String(), "github ci verdict ignored:")) {
				t.Fatal("untrusted verdict did not take the CI ignore branch")
			}
			if tc.untrustedVerdict && len(linesStarting(logged.String(), "github recorded ")) != 0 {
				t.Fatal("ignored CI delivery logged a stored record")
			}
			lines := linesStarting(logged.String(), "github delivery outcome ")
			if tc.effect == "" {
				if len(lines) != 0 {
					t.Fatalf("failed delivery logged outcome %q", lines)
				}
				if got := linesStarting(logged.String(), "github "); !slices.Contains(got, tc.failure) {
					t.Fatalf("failed delivery logged %q, want the failure line %q", got, tc.failure)
				}
				return
			}
			want := fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q", "outcome-delivery", "101", tc.effect)
			if tc.effect == "ci-recorded" {
				want += " records=1"
			}
			if tc.untrustedVerdict {
				want += " records=0"
			}
			if len(lines) != 1 || lines[0] != want {
				t.Fatalf("outcome lines = %q, want %q", lines, want)
			}
		})
	}
}
