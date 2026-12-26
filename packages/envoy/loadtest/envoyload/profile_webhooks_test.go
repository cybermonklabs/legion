package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/webhook"
)

type profileWebhookRig struct {
	ctx    context.Context
	bus    *bus.Client
	ci     *cistore.Store
	js     nats.JetStreamContext
	github http.Handler
	slack  http.Handler
	work   loadWorkload
}

func newProfileWebhookRig(t *testing.T) *profileWebhookRig {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	server, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), NoSigs: true, NoLog: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	go server.Start()
	t.Cleanup(server.Shutdown)
	if !workloadTestServerReady(t, server) {
		t.Fatal("NATS did not become ready")
	}
	conn, err := nats.Connect(server.ClientURL(), nats.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamSubjects(), Duplicates: contracts.DeliveryDuplicateWindow,
	}, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	client, err := bus.Connect([]string{server.ClientURL()},
		bus.WithName("profile-webhooks"),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }),
		bus.WithCredential(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	bus.CreateCopiedBucketsOn(conn)
	ci, err := cistore.Open(ctx, conn, logging.New("profile-webhooks"), cistore.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ci.StopWatch)
	if err := ci.WaitForCacheReady(ctx); err != nil {
		t.Fatal(err)
	}
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	return &profileWebhookRig{
		ctx: ctx, bus: client, ci: ci, js: js,
		github: webhook.GitHubHandler("profile-secret", "@legion", "", client, ci, budget),
		slack:  webhook.SlackHandler("profile-secret", client, budget),
		work:   loadWorkload{webhookSecret: "profile-secret"},
	}
}

func (r *profileWebhookRig) lastSequence(t *testing.T) uint64 {
	t.Helper()
	info, err := r.js.StreamInfo(bus.Stream, nats.Context(r.ctx))
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}

func (r *profileWebhookRig) post(t *testing.T, hook ProfileWebhook, id string, raw []byte, at time.Time) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/webhook/"+hook.Route, bytes.NewReader(raw)).WithContext(r.ctx)
	request.Header = r.work.webhookHeader(hook, id, raw, at)
	response := httptest.NewRecorder()
	handler := r.github
	if hook.Route == "slack" {
		handler = r.slack
	}
	handler.ServeHTTP(response, request)
	return response
}

func (r *profileWebhookRig) storedAfter(t *testing.T, sequence uint64) []contracts.Envelope {
	t.Helper()
	last := r.lastSequence(t)
	var items []contracts.Envelope
	for sequence++; sequence <= last; sequence++ {
		message, err := r.js.GetMsg(bus.Stream, sequence, nats.Context(r.ctx))
		if err != nil {
			t.Fatal(err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatal(err)
		}
		if err := item.Validate(); err != nil {
			t.Fatalf("stored invalid envelope: %v", err)
		}
		items = append(items, item)
	}
	return items
}

func profileWebhookBody(t *testing.T, hook ProfileWebhook, id string, at time.Time) []byte {
	t.Helper()
	raw, err := profileWebhookPayload(hook, id, at)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func profileWebhookDecoded(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func profileWebhookFields(t *testing.T, item contracts.Envelope) map[string]string {
	t.Helper()
	var fields map[string]string
	if err := json.Unmarshal([]byte(item.Payload), &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestProfileWebhookGitHubActionsReachProductionHandlers(t *testing.T) {
	t.Parallel()
	rig := newProfileWebhookRig(t)
	cases := []struct {
		event   string
		actions []string
		topic   string
		kind    string
	}{
		{"check_run", []string{"completed"}, "notifications.github.example-org.profile-repo.job.37.completed", "job"},
		{"workflow_run", []string{"completed", "in_progress", "requested"}, "notifications.github.example-org.profile-repo.workflow.profile-37_yaml.", "workflow"},
		{"push", []string{"none"}, "notifications.github.example-org.profile-repo.push.branch.profile-37", "push"},
		{"pull_request", []string{"closed", "dequeued", "edited", "enqueued", "labeled", "opened", "ready_for_review", "review_requested", "synchronize"}, "notifications.github.example-org.profile-repo.pr.37", "pr"},
		{"pull_request_review", []string{"dismissed", "edited", "submitted"}, "notifications.github.example-org.profile-repo.pr.37.review", "review"},
		{"pull_request_review_comment", []string{"created"}, "notifications.github.example-org.profile-repo.pr.37.comment", "comment"},
		{"issue_comment", []string{"created", "deleted", "edited"}, "notifications.github.example-org.profile-repo.issue.37.comment", "comment"},
		{"issues", []string{"closed", "edited", "opened"}, "notifications.github.example-org.profile-repo.issue.37", "issue"},
		{"merge_group", []string{"checks_requested", "destroyed"}, "notifications.github.example-org.profile-repo.merge_group", "merge_group"},
	}
	serial := 0
	for _, row := range cases {
		for _, action := range row.actions {
			t.Run(row.event+"/"+action, func(t *testing.T) {
				serial++
				hook := ProfileWebhook{Route: "github", Event: row.event, recipe: &peakWebhook{action: action, notifying: true, target: 37, serial: serial}}
				id := fmt.Sprintf("profile-handler-%d", serial)
				at := time.Now().UTC()
				raw := profileWebhookBody(t, hook, id, at)
				before := rig.lastSequence(t)
				response := rig.post(t, hook, id, raw, at)
				if response.Code != http.StatusOK || response.Body.String() != "ok" {
					t.Fatalf("handler answered %d %q", response.Code, response.Body.String())
				}
				items := rig.storedAfter(t, before)
				if len(items) != 1 {
					t.Fatalf("stored %d envelopes, want exactly one ordinary notification: %+v", len(items), items)
				}
				wantTopic := row.topic
				if row.event == "workflow_run" {
					wantTopic += action
				}
				item := items[0]
				if item.Topic != wantTopic || item.Source != "github" || item.SourceEventID != id {
					t.Fatalf("stored envelope = %+v, want source delivery %s on %s", item, id, wantTopic)
				}
				fields := profileWebhookFields(t, item)
				if fields["kind"] != row.kind || fields["repo"] != "example-org/profile-repo" {
					t.Fatalf("normalized payload = %v, want kind %s and profile repository", fields, row.kind)
				}
				if row.event != "push" && row.event != "check_run" && fields["action"] != action {
					t.Errorf("normalized action = %q, want %q", fields["action"], action)
				}
				if item.PayloadSummary == "" || strings.Contains(item.PayloadSummary, "unknown") {
					t.Errorf("notification has unusable summary %q", item.PayloadSummary)
				}
				switch row.event {
				case "check_run":
					if fields["run_id"] != "37" || fields["job_id"] == "" || fields["status"] != "completed" || fields["conclusion"] != "success" {
						t.Errorf("normalized Actions job = %v", fields)
					}
				case "workflow_run":
					wantStatus := action
					if action == "requested" {
						wantStatus = "queued"
					}
					if fields["status"] != wantStatus || fields["event"] != "workflow_dispatch" || fields["run_attempt"] != "1" || fields["pr_numbers"] != "" {
						t.Errorf("normalized workflow = %v", fields)
					}
				case "push":
					if fields["ref"] != "refs/heads/profile-37" || fields["commit_count"] != "1" || fields["sender"] != "profile-sender" || fields["after"] == fields["before"] {
						t.Errorf("normalized push = %v", fields)
					}
				case "pull_request":
					if fields["base_ref"] != "main" || fields["head_ref"] != "feature/profile" || fields["head_repo"] != "example-org/profile-repo" || fields["head_sha"] == "" || fields["updated_at"] == "" {
						t.Errorf("normalized pull request = %v", fields)
					}
					if action == "synchronize" && (fields["before"] == "" || fields["before"] == fields["head_sha"]) {
						t.Errorf("synchronize lost its old head: %v", fields)
					}
					if (action == "edited" || action == "dequeued" || action == "enqueued") && fields["before"] != "" {
						t.Errorf("non-push PR action manufactured a before head: %v", fields)
					}
				case "pull_request_review":
					wantState := "approved"
					if action == "dismissed" {
						wantState = "dismissed"
					}
					if fields["state"] != wantState || fields["review_id"] == "" || fields["submitted_at"] == "" || fields["commit_id"] == "" || fields["commit_id"] != fields["head_sha"] {
						t.Errorf("normalized review = %v", fields)
					}
				case "issue_comment":
					if action == "edited" && (fields["body_changed"] != "true" || fields["body"] != "") {
						t.Errorf("edited comment rendered as a new body: %v", fields)
					}
				case "merge_group":
					if fields["base_ref"] != "refs/heads/main" || fields["head_sha"] == "" || !strings.HasPrefix(fields["head_ref"], "refs/heads/gh-readonly-queue/main/") {
						t.Errorf("normalized merge group = %v", fields)
					}
					if action == "destroyed" && fields["reason"] != "merged" {
						t.Errorf("destroyed merge group lost reason: %v", fields)
					}
				}
			})
		}
	}
}

func TestProfileWebhookNonnotifyingGitHubRecordsOnlyAttributedSuiteFacts(t *testing.T) {
	t.Parallel()
	rig := newProfileWebhookRig(t)
	for serial, row := range []struct{ event, action string }{
		{"check_run", "completed"}, {"check_run", "created"},
		{"check_suite", "completed"}, {"check_suite", "requested"},
		{"workflow_run", "completed"}, {"workflow_run", "in_progress"}, {"workflow_run", "requested"},
	} {
		t.Run(row.event+"/"+row.action, func(t *testing.T) {
			hook := ProfileWebhook{Route: "github", Event: row.event, recipe: &peakWebhook{action: row.action, target: 1, serial: serial + 1}}
			id := fmt.Sprintf("fresh-ci-%d", serial)
			at := time.Now().UTC()
			raw := profileWebhookBody(t, hook, id, at)
			body := profileWebhookDecoded(t, raw)
			if row.event != "workflow_run" && row.action != "requested" {
				observation, ok := contracts.GithubCIUnattributed(row.event, body, "")
				if !ok || observation.SHA == "" || observation.AppID != contracts.GithubActionsAppID {
					t.Fatalf("no valid, unattributed Actions observation: %+v, ok=%t", observation, ok)
				}
			}
			before := rig.lastSequence(t)
			response := rig.post(t, hook, id, raw, at)
			if response.Code != http.StatusOK || response.Body.String() != "ok" {
				t.Fatalf("valid no-notify delivery answered %d %q", response.Code, response.Body.String())
			}
			if items := rig.storedAfter(t, before); len(items) != 0 {
				t.Fatalf("no-notify delivery stored ordinary notifications: %+v", items)
			}
			if row.event == "workflow_run" {
				observations := contracts.GithubSuiteEventObservations(row.event, body)
				if len(observations) != 1 || observations[0].Number != "1" {
					t.Fatalf("workflow lost its attributed suite observation: %+v", observations)
				}
				reader, err := cistore.OpenReader(rig.bus.Connection(), rig.bus.JS())
				if err != nil {
					t.Fatal(err)
				}
				observation := observations[0]
				state, present, err := reader.Head(rig.ctx, "example-org", "profile-repo", "1", observation.SHA)
				if err != nil || !present {
					t.Fatalf("attributed workflow wrote no CI record: present=%t error=%v", present, err)
				}
				facts := state.SuiteFacts[observation.SuiteID]
				if len(state.SuiteFacts) != 1 || len(state.Checks) != 0 || facts.Event != "pull_request" || facts.Path != ".github/workflows/profile-1.yaml" || len(facts.Attempts) != 1 || facts.Attempts[0].Number != 1 || cistore.SettlementReady(state) {
					t.Fatalf("workflow record = %+v, want only non-settling attributed suite facts", state)
				}
			}
		})
	}
	kv, err := bus.OpenKeyValue(rig.ctx, rig.bus.Connection(), rig.bus.JS(), bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	status, err := kv.Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.Values() != 3 {
		t.Fatalf("CI store contains %d records, want only the three attributed workflows", status.Values())
	}
}

func TestProfileWebhookBranchControlsChangeProductionEffects(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC()
	for _, row := range []struct {
		name, event, action string
		change              func(map[string]any)
		want                int
	}{
		{"Actions job on feature branch", "check_run", "completed", func(body map[string]any) {
			body["check_run"].(map[string]any)["check_suite"].(map[string]any)["head_branch"] = "feature/profile"
		}, 0},
		{"workflow on default branch", "workflow_run", "completed", func(body map[string]any) {
			body["workflow_run"].(map[string]any)["head_branch"] = "main"
		}, 2},
		{"edited review with mention", "pull_request_review", "edited", func(body map[string]any) {
			body["review"].(map[string]any)["body"] = "@legion review text"
		}, 1},
		{"submitted review with mention", "pull_request_review", "submitted", func(body map[string]any) {
			body["review"].(map[string]any)["body"] = "@legion review text"
		}, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newProfileWebhookRig(t)
			hook := ProfileWebhook{Route: "github", Event: row.event, recipe: &peakWebhook{action: row.action, notifying: true, target: 37, serial: 1}}
			body := profileWebhookDecoded(t, profileWebhookBody(t, hook, row.name, at))
			row.change(body)
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			response := rig.post(t, hook, row.name, raw, at)
			if response.Code != http.StatusOK {
				t.Fatalf("control answered %d %q", response.Code, response.Body.String())
			}
			if items := rig.storedAfter(t, 0); len(items) != row.want {
				t.Fatalf("control stored %d envelopes, want %d: %+v", len(items), row.want, items)
			}
		})
	}
}

func TestProfileWebhookSlackCallbackAndGenuineRetryUsePublisherDedupe(t *testing.T) {
	t.Parallel()
	rig := newProfileWebhookRig(t)
	hook := ProfileWebhook{Route: "slack", Event: "event_callback", recipe: &peakWebhook{notifying: true, target: 37, serial: 1}}
	at := time.Now().UTC()
	info, err := rig.js.StreamInfo(bus.Stream, nats.Context(rig.ctx))
	if err != nil {
		t.Fatal(err)
	}
	if info.Config.Duplicates != 72*time.Hour {
		t.Fatalf("notification duplicate window = %s, want 72h", info.Config.Duplicates)
	}
	raw := profileWebhookBody(t, hook, "slack-callback-one", at)
	response := rig.post(t, hook, "slack-callback-one", raw, at)
	if response.Code != http.StatusOK || response.Body.String() != "ok" {
		t.Fatalf("Slack delivery answered %d %q", response.Code, response.Body.String())
	}
	retry := httptest.NewRequest(http.MethodPost, "/webhook/slack", bytes.NewReader(raw)).WithContext(rig.ctx)
	retry.Header = rig.work.webhookHeader(hook, "slack-callback-one", raw, time.Now().UTC())
	retry.Header.Set("X-Slack-Retry-Num", "1")
	retry.Header.Set("X-Slack-Retry-Reason", "http_timeout")
	retried := httptest.NewRecorder()
	rig.slack.ServeHTTP(retried, retry)
	if retried.Code != http.StatusOK || retried.Body.String() != "ok" {
		t.Fatalf("Slack retry answered %d %q", retried.Code, retried.Body.String())
	}
	items := rig.storedAfter(t, 0)
	if len(items) != 1 || items[0].Topic != "notifications.slack.TPROFILE.C37.message" || items[0].SourceEventID != "slack-callback-one" {
		t.Fatalf("callback and genuine retry stored %+v, want one channel notification", items)
	}
	fields := profileWebhookFields(t, items[0])
	if fields["event_type"] != "message" || fields["channel_id"] != "C37" || fields["thread_ts"] != "" {
		t.Fatalf("normalized Slack callback = %v", fields)
	}
	body := profileWebhookDecoded(t, raw)
	body["event_id"] = "slack-callback-two"
	distinct, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	response = rig.post(t, hook, "slack-callback-two", distinct, at)
	if response.Code != http.StatusOK || len(rig.storedAfter(t, 0)) != 2 {
		t.Fatalf("a distinct event was treated as a retry: status=%d body=%q", response.Code, response.Body.String())
	}
	invalid := httptest.NewRequest(http.MethodPost, "/webhook/slack", bytes.NewReader(raw)).WithContext(rig.ctx)
	timestamp, signature := SignSlackDelivery("wrong-secret", time.Now().UTC(), raw)
	invalid.Header.Set("X-Slack-Request-Timestamp", timestamp)
	invalid.Header.Set("X-Slack-Signature", signature)
	refused := httptest.NewRecorder()
	rig.slack.ServeHTTP(refused, invalid)
	if refused.Code != http.StatusUnauthorized || len(rig.storedAfter(t, 0)) != 2 {
		t.Fatalf("foreign-secret callback answered %d and changed its stored effects", refused.Code)
	}
}

func TestProfileWebhookPayloadRejectsUnsupportedRecipes(t *testing.T) {
	t.Parallel()
	for _, hook := range []ProfileWebhook{
		{Route: "github", Event: "push"},
		{Route: "unknown", Event: "push", recipe: &peakWebhook{action: "none", notifying: true, target: 1}},
		{Route: "github", Event: "deployment", recipe: &peakWebhook{action: "none", notifying: true, target: 1}},
		{Route: "github", Event: "pull_request", recipe: &peakWebhook{action: "invented", notifying: true, target: 1}},
		{Route: "github", Event: "check_run", recipe: &peakWebhook{action: "created", notifying: true, target: 1}},
		{Route: "github", Event: "check_suite", recipe: &peakWebhook{action: "completed", notifying: true, target: 1}},
		{Route: "github", Event: "pull_request", recipe: &peakWebhook{action: "opened", target: 1}},
		{Route: "slack", Event: "url_verification", recipe: &peakWebhook{notifying: true, target: 1}},
		{Route: "slack", Event: "event_callback", recipe: &peakWebhook{serial: 1}},
	} {
		if raw, err := profileWebhookPayload(hook, "invalid-recipe", time.Now().UTC()); err == nil || raw != nil {
			t.Errorf("unsupported recipe %+v returned %s, %v", hook, raw, err)
		}
	}
	hook := ProfileWebhook{Route: "github", Event: "push", recipe: &peakWebhook{action: "none", notifying: true, target: 1}}
	if _, err := profileWebhookPayload(hook, "", time.Now().UTC()); err == nil {
		t.Error("empty delivery identity was accepted")
	}
}
