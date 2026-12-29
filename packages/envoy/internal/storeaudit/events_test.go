package storeaudit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	eventSettle = 10 * time.Second
	eventPoll   = 200 * time.Millisecond
	auditRole   = "reviewer"
)

type event struct {
	name  string
	send  func(c *cluster, t testing.TB, l *launch, s *started) (steps []string, err error)
	again bool
}

var (
	reconnect          = event{name: "reconnect", send: (*cluster).reconnect}
	ciCopyReference    = event{name: "ci-copy-reference", send: (*cluster).ciCopyReference}
	ciVerificationRead = event{name: "ci-verification-read", send: (*cluster).ciVerificationRead, again: true}
	issueOutbox        = event{name: "issue-outbox", send: (*cluster).issueOutbox}
	roleComment        = event{name: "role-comment", send: (*cluster).roleComment, again: true}
	roleRoutedOutbox   = event{name: "role-routed-outbox", send: (*cluster).roleRoutedOutbox, again: true}
)

func (c *cluster) send(t testing.TB, l *launch, s *started, events []event) []sent {
	t.Helper()
	var all []sent
	for _, event := range events {
		steps, err := event.send(c, t, l, s)
		done := sent{Event: event.name, Steps: steps}
		if err != nil {
			done.Failed = err.Error()
		}
		all = append(all, done)
	}
	return all
}

func (l *launch) startAPIProcess(t testing.TB) {
	t.Helper()
	env := maps.Clone(l.env)
	maps.DeleteFunc(env, func(setting, _ string) bool {
		_, period := testPeriods[setting]
		return period || slices.Contains([]string{"DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_MERGE_WINDOW_WORKER_URL", "NATS_URLS"}, setting)
	})
	env["DISPATCH_NATS_DISABLED"], env["DISPATCH_ROLES"], env["HOME"] = "1", "api", t.TempDir()
	binary := build(t, dispatchBinary, "")
	migrate(t, binary, env)
	l.api = startProgram(t, "the API process beside "+l.process.name, binary, env)
	testwait.UntilPolling(t, poll, "the API process beside "+l.process.name+" to serve", func() (string, bool) {
		if l.api.exited() {
			t.Fatalf("the API process beside %s ended before it served:\n%s", l.process.name, l.api.Output.String())
		}
		status, answer := l.api.call(t, http.MethodGet, "/readyz", "", nil, 2*time.Second)
		return answer, status == http.StatusOK
	})
}

func (l *launch) front(s *started) *started {
	if l.api != nil {
		return l.api
	}
	return s
}

func (c *cluster) reconnectOnce(t testing.TB, l *launch, s *started) ([]string, error) {
	t.Helper()
	seen := len(s.Output.String())
	dropped := c.kick(t, l.process.user())
	if len(dropped) == 0 {
		return nil, errors.New("the process had no connection to drop")
	}
	steps := []string{fmt.Sprintf("dropped the connections %q", dropped)}
	var missing []string
	if !testwait.Holds(eventSettle, eventPoll, func() bool {
		missing = unreconnected(dropped, s.Output.String()[seen:])
		return len(missing) == 0
	}) {
		return steps, fmt.Errorf("the output logged no reconnect of %q within %s", missing, eventSettle)
	}
	return append(steps, "each connection logged its reconnect"), nil
}

func (c *cluster) reconnect(t testing.TB, l *launch, s *started) ([]string, error) {
	t.Helper()
	const rounds = 500
	began, done, doubles, failed := time.Now(), 0, 0, 0
	for done < rounds && time.Since(began) < 9*time.Minute {
		steps, err := c.reconnectOnce(t, l, s)
		done++
		if len(steps) > 0 {
			names := map[string]int{}
			for i, part := range strings.Split(steps[0], `"`) {
				if i%2 == 1 {
					names[part]++
				}
			}
			for _, times := range names {
				if times > 1 {
					doubles++
					break
				}
			}
		}
		if err != nil {
			failed++
			t.Logf("STRESS round %d failed: %v; %q", done, err, steps)
		}
	}
	t.Logf("STRESS rounds=%d with_a_double_drop=%d failed=%d in %s", done, doubles, failed, time.Since(began).Round(time.Second))
	return []string{"stress"}, nil
}

func unreconnected(dropped []string, output string) []string {
	const message = "envoy nats reconnected"
	logged := map[string]int{}
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if !strings.Contains(line, message) {
			continue
		}
		if name, ok := attribute(line, "name"); ok {
			logged[name]++
		}
	}
	var missing []string
	for _, name := range dropped {
		if logged[name] == 0 {
			missing = append(missing, name)
			continue
		}
		logged[name]--
	}
	return missing
}

func (c *cluster) ciCopyReference(t testing.TB, l *launch, s *started) ([]string, error) {
	t.Helper()
	const session, owner, repo = "storeaudit-ci-follower", "storeaudit", "audit"
	registration, err := json.Marshal(listenerwire.SubscribeRequest{
		SessionID:      session,
		SelfSubscribed: true,
		Topics:         []string{contracts.LegacyAgentSubject(session), contracts.GithubSubject(owner, repo, contracts.GithubCIKind+".>")},
		Delivery:       &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "storeaudit"},
	})
	if err != nil {
		t.Fatal(err)
	}
	status, answer := s.call(t, http.MethodPost, "/v1/interests/subscribe", string(registration), l.bearer(), eventSettle)
	steps := []string{fmt.Sprintf("subscribe the session %s: %d", session, status)}
	if status != http.StatusOK {
		return steps, fmt.Errorf("the subscription was answered %d: %s", status, answer)
	}
	const raw = `{"action":"completed","repository":{"full_name":"` + owner + "/" + repo + `"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	input := contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowJob, Delivery: "storeaudit-delivery", EventID: "raw", TraceID: "storeaudit"}
	if err := json.Unmarshal([]byte(raw), &input.Body); err != nil {
		t.Fatal(err)
	}
	copied, ok := contracts.GithubCICopy(input, []byte(raw))
	if !ok {
		t.Fatal("the rig's workflow_job delivery has no CI copy")
	}
	input.EventID = "receipt"
	receipt, err := contracts.GitHubCIReceiptForCopy(input, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	reference := contracts.GitHubCICopyReference(copied, receipt)
	data, err := json.Marshal(reference)
	if err != nil {
		t.Fatal(err)
	}
	conn := c.connect(t, 0)
	if !testwait.Holds(eventSettle, eventPoll, func() bool { return c.follows(t, conn, session, reference.Topic) }) {
		return steps, fmt.Errorf("no durable of the session followed %s within %s", reference.Topic, eventSettle)
	}
	seen := len(s.Output.String())
	if err := errors.Join(conn.Publish(reference.Topic, data), conn.Flush()); err != nil {
		return steps, fmt.Errorf("publish the reference %s: %w", reference.Topic, err)
	}
	steps = append(steps, "published the reference "+reference.Topic)
	if !testwait.Holds(eventSettle, eventPoll, func() bool {
		return strings.Contains(s.Output.String()[seen:], `"subject":"`+reference.Topic+`"`)
	}) {
		return steps, fmt.Errorf("the relay logged no line of the reference within %s", eventSettle)
	}
	return append(steps, "the relay logged what it did with the reference"), nil
}

func (c *cluster) follows(t testing.TB, conn *nats.Conn, session, subject string) bool {
	t.Helper()
	name, ok := bus.SessionConsumerName(session)
	if !ok {
		t.Fatalf("the session %s has no consumer name", session)
	}
	return slices.ContainsFunc(listAll[nats.ConsumerInfo](t, c, conn, consumerRequests+"LIST."+bus.Stream), func(info nats.ConsumerInfo) bool {
		filters := append([]string{info.Config.FilterSubject}, info.Config.FilterSubjects...)
		return (info.Name == name || info.Config.Metadata[consumernames.SessionIDMetadataKey] == session) &&
			slices.ContainsFunc(filters, func(filter string) bool { return filter != "" && server.SubjectsCollide(filter, subject) })
	})
}

var dispatchPerson = map[string]string{"X-Dispatch-User": "storeaudit"}

func newIssue(t testing.TB, s *started, project, fields string) (key string, steps []string, err error) {
	t.Helper()
	status, _ := s.call(t, http.MethodPost, "/api/v1/projects", `{"key":"`+project+`","name":"Store audit `+project+`"}`, dispatchPerson, eventSettle)
	steps = []string{fmt.Sprintf("create the project %s: %d", project, status)}
	status, body := s.call(t, http.MethodPost, "/api/v1/issues", `{"project":"`+project+`",`+fields+`,"force":true}`, dispatchPerson, eventSettle)
	steps = append(steps, fmt.Sprintf("create an issue: %d", status))
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal([]byte(body), &issue); err != nil || issue.Key == "" {
		return "", steps, fmt.Errorf("the issue was answered %d: %s", status, body)
	}
	return issue.Key, steps, nil
}

func (c *cluster) ciVerificationRead(t testing.TB, l *launch, s *started) ([]string, error) {
	t.Helper()
	s = l.front(s)
	const owner, repo = "storeaudit", "ci-verification"
	key, steps, err := newIssue(t, s, "CIREAD", `"title":"CI verification","spec":"A head is read.","repo":"`+owner+"/"+repo+`"`)
	if err != nil {
		return steps, err
	}
	path := "/api/v1/ci-verification?issue=" + key + "&owner=" + owner + "&repo=" + repo + "&number=1&sha=" + strings.Repeat("a", 40)
	status, body := s.call(t, http.MethodGet, path, "", dispatchPerson, eventSettle)
	steps = append(steps, fmt.Sprintf("GET %s: %d", path, status))
	if status != http.StatusNotFound {
		return steps, fmt.Errorf("the CI verification of a head that no record holds was answered %d, not 404: %s", status, body)
	}
	return steps, nil
}

func (c *cluster) issueOutbox(t testing.TB, l *launch, s *started) ([]string, error) {
	t.Helper()
	s = l.front(s)
	const project = "OUTBOX"
	queued := time.Now()
	key, steps, err := newIssue(t, s, project, `"title":"An event to publish","spec":"The outbox publishes it."`)
	if err != nil {
		return steps, err
	}
	js, subject := c.jetStream(t), contracts.DispatchIssueSubject(project, key, "issue.created")
	last := error(nats.ErrMsgNotFound)
	if !testwait.Holds(eventSettle, eventPoll, func() bool {
		var message *nats.RawStreamMsg
		if message, last = js.GetLastMsg(bus.Stream, subject, nats.MaxWait(time.Second)); last == nil && message.Time.Before(queued) {
			last = fmt.Errorf("the last one is of %s, before the issue", message.Time.Format(time.RFC3339Nano))
		}
		return last == nil
	}) {
		return steps, fmt.Errorf("%s held no %s of the issue within %s: %w", bus.Stream, subject, eventSettle, last)
	}
	return append(steps, bus.Stream+" holds "+subject), nil
}

func (c *cluster) roleComment(t testing.TB, l *launch, s *started) ([]string, error) {
	t.Helper()
	claimed, steps := c.claimRole(t)
	l.listener.claimed.Store(claimed)
	key, created, err := newIssue(t, s, "ROUTED", `"title":"An issue of a role","spec":"Its events go to a role."`)
	steps = append(steps, created...)
	if err != nil {
		return steps, err
	}
	status, body := s.call(t, http.MethodPatch, "/api/v1/issues/"+key, `{"route":"role:`+auditRole+`"}`, dispatchPerson, eventSettle)
	steps = append(steps, fmt.Sprintf("route the issue to role:%s: %d", auditRole, status))
	if status != http.StatusOK {
		return steps, fmt.Errorf("the route was answered %d, not 200: %s", status, body)
	}
	status, body = s.call(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", `{"body":"Please read this."}`, dispatchPerson, eventSettle)
	var answer struct {
		Recipients json.RawMessage `json:"write_recipients"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &answer) != nil {
		return steps, fmt.Errorf("the comment was answered %d, not 201 with its recipients: %s", status, body)
	}
	steps = append(steps, fmt.Sprintf("comment on the issue: %d, its recipients %s", status, answer.Recipients))
	if held := c.stores(t, c.connect(t, 0)); claimed && slices.Contains(held, "KV_"+bus.SessionBucket) && !namesHolder(answer.Recipients) {
		return steps, fmt.Errorf("the comment's recipients name no holder %s of the role %s: %s", auditHolder, auditRole, answer.Recipients)
	}
	return steps, nil
}

func namesHolder(recipients json.RawMessage) bool {
	var named model.WriteRecipients
	return json.Unmarshal(recipients, &named) == nil && slices.ContainsFunc(named.Items, func(item model.WriteRecipient) bool {
		return item.Kind == "role" && item.ID == auditRole && item.SessionID != nil && *item.SessionID == auditHolder
	})
}

func (c *cluster) roleRoutedOutbox(t testing.TB, l *launch, s *started) ([]string, error) {
	t.Helper()
	before := l.listener.taken.Load()
	claimed, steps := c.claimRole(t)
	l.listener.claimed.Store(claimed)
	s = l.front(s)
	key, created, err := newIssue(t, s, "AUDIT", `"title":"Role mention","spec":"A role is mentioned."`)
	steps = append(steps, created...)
	if err != nil {
		return steps, err
	}
	status, body := s.call(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", `{"body":"Please read this.","mentions":[{"target":"role:`+auditRole+`"}]}`, dispatchPerson, eventSettle)
	steps = append(steps, fmt.Sprintf("comment to role:%s: %d", auditRole, status))
	if status != http.StatusCreated {
		return steps, fmt.Errorf("the comment was answered %d, not 201: %s", status, body)
	}
	settled, err := outboxSettled(t, l.env["DATABASE_URL"], key)
	steps = append(steps, settled)
	if err == nil && l.listener.taken.Load() == before {
		return steps, errors.New("the outbox published the comment event and the listener took no message for the role")
	}
	return steps, err
}

func (c *cluster) claimRole(t testing.TB) (claimed bool, steps []string) {
	t.Helper()
	if store := "KV_" + bus.RoleClaimBucket; !slices.Contains(c.stores(t, c.connect(t, 0)), store) {
		return false, []string{"no claim of " + auditRole + ", as the hub holds no " + store}
	}
	c.put(t, bus.RoleClaimBucket, auditRole, fmt.Sprintf(`{"holder_session_id":%q,"claimed_at":%d}`, auditHolder, time.Now().UnixMilli()))
	return true, []string{"the admin claimed the role " + auditRole}
}

func outboxSettled(t testing.TB, database, issue string) (string, error) {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = conn.Close(ctx)
	}()
	var published bool
	var attempts int
	var failure string
	if !testwait.Holds(eventSettle, eventPoll, func() bool {
		if err := conn.QueryRow(testwait.Context(t), `select published_at is not null, attempt_count, coalesce(publish_error, '') from events where issue_key = $1 and type = 'comment.created'`, issue).Scan(&published, &attempts, &failure); err != nil {
			t.Fatalf("read the outbox's attempts of %s's comment event: %v", issue, err)
		}
		return published
	}) {
		return "the outbox holds the comment event", fmt.Errorf("the outbox did not publish the comment event within %s: %d attempts, its last error %q", eventSettle, attempts, failure)
	}
	return fmt.Sprintf("the outbox published the comment event after %d failed attempts", attempts), nil
}

func TestADroppedConnectionNeedsAReconnectLineOfItsOwn(t *testing.T) {
	const listener, lane = "envoy-listener audit-host-1", "envoy-role-lane"
	structured := `{"time":"2026-12-24T22:43:57.1Z","level":"INFO","msg":"envoy nats reconnected","name":"` + listener + `","server":"2 of 3"}` + "\n"
	text := `time=2026-12-24T22:43:57.100Z level=INFO msg="envoy nats reconnected" name=` + lane + ` server="2 of 3"` + "\n"
	plain := `2026/12/24 22:43:57 INFO envoy nats reconnected name="` + listener + `" server="2 of 3"` + "\n"
	for _, row := range []struct {
		name, output     string
		dropped, missing []string
	}{
		{"a line of each", structured + text, []string{listener, lane}, nil},
		{"one line for two connections of a name", plain, []string{listener, listener}, []string{listener}},
		{"another connection's line", text, []string{listener}, []string{listener}},
		{"a line of another message", strings.ReplaceAll(structured, "reconnected", "disconnected"), []string{listener}, []string{listener}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if missing := unreconnected(row.dropped, row.output); !slices.Equal(missing, row.missing) {
				t.Fatalf("no reconnect line of %q, want %q", missing, row.missing)
			}
		})
	}
}
