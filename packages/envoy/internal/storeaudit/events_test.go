package storeaudit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	eventSettle = 30 * time.Second
	eventPoll   = 200 * time.Millisecond
	auditRole   = "reviewer"
)

type event struct {
	name  string
	drive func(c *cluster, t testing.TB, l *launch, s *started) (steps []string, err error)
}

var (
	reconnect          = event{"reconnect", (*cluster).reconnect}
	ciCopyReference    = event{"ci-copy-reference", (*cluster).ciCopyReference}
	ciVerificationRead = event{"ci-verification-read", (*cluster).ciVerificationRead}
	issueOutbox        = event{"issue-outbox", (*cluster).issueOutbox}
	roleComment        = event{"role-comment", (*cluster).roleComment}
	roleRoutedOutbox   = event{"role-routed-outbox", (*cluster).roleRoutedOutbox}
)

func (c *cluster) reconnect(t testing.TB, l *launch, s *started) ([]string, error) {
	t.Helper()
	seen := len(s.Output.String())
	dropped := c.kick(t, l.process.user())
	steps := []string{fmt.Sprintf("dropped the connections %q", dropped)}
	if len(dropped) == 0 {
		return steps, errors.New("the process had no connection to drop")
	}
	var missing []string
	if !testwait.Holds(eventSettle, eventPoll, func() bool {
		missing = unreconnected(dropped, s.Output.String()[seen:])
		return len(missing) == 0
	}) {
		return steps, fmt.Errorf("the output logged no reconnect of %q within %s", missing, eventSettle)
	}
	return append(steps, "each connection logged its reconnect"), nil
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
	if !testwait.Holds(eventSettle, eventPoll, func() bool { return follows(t, conn, session, reference.Topic) }) {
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

func follows(t testing.TB, conn *nats.Conn, session, subject string) bool {
	t.Helper()
	name, ok := bus.SessionConsumerName(session)
	if !ok {
		t.Fatalf("the session %s has no consumer name", session)
	}
	return slices.ContainsFunc(listAll[nats.ConsumerInfo](t, conn, "$JS.API.CONSUMER.LIST."+bus.Stream), func(info nats.ConsumerInfo) bool {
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
		if message, last = js.GetLastMsg(bus.Stream, subject); last == nil && message.Time.Before(queued) {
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
	_, _, steps, err := c.commentToRole(t, l, s)
	return steps, err
}

func (c *cluster) commentToRole(t testing.TB, l *launch, s *started) (key string, claimed bool, steps []string, err error) {
	t.Helper()
	claimed, steps, err = c.claimRole(t)
	if err != nil {
		return "", claimed, steps, err
	}
	l.listener.claimed.Store(claimed)
	key, created, err := newIssue(t, l.front(s), "AUDIT", `"title":"Role mention","spec":"A role is mentioned."`)
	steps = append(steps, created...)
	if err != nil {
		return "", claimed, steps, err
	}
	status, body := l.front(s).call(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", `{"body":"Please read this.","mentions":[{"target":"role:`+auditRole+`"}]}`, dispatchPerson, eventSettle)
	steps = append(steps, fmt.Sprintf("comment to role:%s: %d", auditRole, status))
	if status != http.StatusCreated {
		return "", claimed, steps, fmt.Errorf("the comment was answered %d, not 201: %s", status, body)
	}
	return key, claimed, steps, nil
}

func (c *cluster) roleRoutedOutbox(t testing.TB, l *launch, s *started) ([]string, error) {
	t.Helper()
	before := l.listener.taken.Load()
	key, claimed, steps, err := c.commentToRole(t, l, s)
	if err != nil {
		return steps, err
	}
	settled, err := outboxSettled(t, l.env["DATABASE_URL"], key, claimed)
	steps = append(steps, settled)
	if err == nil && claimed && l.listener.taken.Load() == before {
		return steps, errors.New("the outbox settled the comment event and the listener took no message for the role")
	}
	return steps, err
}

func (c *cluster) claimRole(t testing.TB) (claimed bool, steps []string, err error) {
	t.Helper()
	conn := c.connect(t, 0)
	if store := "KV_" + bus.RoleClaimBucket; !slices.Contains(c.stores(t, conn), store) {
		return false, []string{"no claim of " + auditRole + ", as the hub holds no " + store}, nil
	}
	claim := fmt.Sprintf(`{"holder_session_id":%q,"claimed_at":%d}`, auditHolder, time.Now().UnixMilli())
	js, err := conn.JetStream(nats.MaxWait(apiWait))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish("$KV."+bus.RoleClaimBucket+"."+auditRole, []byte(claim)); err != nil {
		return false, nil, fmt.Errorf("claim the role %s: %w", auditRole, err)
	}
	return true, []string{"the admin claimed the role " + auditRole}, nil
}

func outboxSettled(t testing.TB, database, issue string, publishes bool) (string, error) {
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
		return published || !publishes && attempts > 0
	}) {
		return "the outbox holds the comment event", fmt.Errorf("the outbox did not settle the comment event within %s: published %t, %d attempts, its last error %q", eventSettle, published, attempts, failure)
	}
	return fmt.Sprintf("the outbox settled the comment event: published %t, %d failed attempts", published, attempts), nil
}
