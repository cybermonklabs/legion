package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type ruleProjectOutboxPost struct {
	project      string
	issue        string
	role         string
	deliveryRole string
	delivery     string
	message      string
	event        int64
	copy         bus.StoredMessage
}

func seedRuleProjectOutboxProducers(t *testing.T, world *driveWorld) {
	t.Helper()
	awaitSettledDocuments(t, world.raw)
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bustest.Held(t, bus.WithName(t.Name()+" producer publisher"))...)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { bustest.Close(t, client) })
	seedRuleProjectPullRequestProducers(t, world, uri, client)

	listener, mentions := newMentionListener(t)
	keptListener := ruleProjectProducerKeptListener(t, listener.Config.Handler, client)
	served := world.rig.served
	previousListener := served.deps.Envoy
	served.deps.Envoy = dispatchenvoy.New(keptListener.URL,
		dispatchenvoy.WithAccountTokenFile(testEnvoyAccountTokenFile(t, keptListener.URL)),
		dispatchenvoy.WithTimeout(pastTheRun))
	defer func() { served.deps.Envoy = previousListener }()

	var posts []ruleProjectOutboxPost
	for _, project := range []string{"ACME", "BETA"} {
		issue := world.values["producer"+project+"Issue"]
		before := readMarkedIssueState(t, world.raw, issue)
		writeID := uuid.NewString()
		status := "todo"
		if before.status == status {
			status = "in_progress"
		}
		world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v2/issues/"+issue+"/status-writes", map[string]any{
			"status": status, "expected_sequence": before.lastSeq, "write_id": writeID,
		}, http.StatusOK)
		var marked string
		if err := world.raw.Pool.QueryRow(t.Context(), `
			select e.payload->>'write_id' from event_write_ids w join events e on e.id=w.event_id
			where w.write_id=$1::uuid and w.issue_key=$2 and e.issue_key=$2
		`, writeID, issue).Scan(&marked); err != nil || marked != writeID {
			t.Fatalf("%s marked status producer: write_id=%q, error=%v", project, marked, err)
		}
		world.values["producer"+project+"WriteID"] = writeID

		world.as(t, ruleProjectProducerPerson, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]any{"route": "session:s1"}, http.StatusOK)
		reached, release := mentions.stall("s1")
		testcleanup.Add(t, release)
		post := func(body string) string {
			return createThreadComment(t, world.rig.handler, issue, map[string]any{
				"body": body, "mentions": []map[string]any{{"target": "session:s1", "delivery": "steer"}},
			}, ruleProjectProducerPerson).ID
		}
		sending := post(project + " first mention holds its session lane.")
		testwait.Receive(t, "the producer's first mention to reach its held listener", reached)
		queued := post(project + " second mention waits on the held lane.")
		if !claimedPending(t, world.raw, queued, "session:s1") {
			t.Fatalf("%s's real queued mention has no live sender claim", project)
		}
		ruleProjectProducerAwaitRows(t, world, project+" mention ledger", `
			select count(*) from comment_mentions where comment_id=$1 and target='session:s1' and resolved_session_id='s1'
		`, 1, queued)
		world.values["producer"+project+"FallbackComment"] = queued
		ageAttempts(t, world.raw, sending, queued)
		stop := startRuleProjectProducerOutbox(t, world, client)
		awaitFallbackCopies(t, world.raw, queued, []string{contracts.LegacyAgentSubject("s1")}, false)
		release()
		if attempts := settledCommentDeliveries(t, world.raw, queued); !allSent(attempts) {
			t.Fatalf("%s's released mention did not reach s1: %+v", project, attempts)
		}
		copies := awaitFallbackCopies(t, world.raw, queued, []string{contracts.LegacyAgentSubject("s1")}, true)
		if copies[0].published {
			t.Fatalf("%s's fallback published after its real mention reached s1", project)
		}
		stop()

		role := "producer-" + strings.ToLower(project) + "-route"
		deliveryRole := "producer-" + strings.ToLower(project) + "-delivery"
		world.as(t, ruleProjectProducerPerson, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]any{"route": "role:" + role}, http.StatusOK)
		comment := createThreadComment(t, world.rig.handler, issue, map[string]any{
			"body":     project + " keeps the role's delivery until its expiry notice.",
			"mentions": []map[string]any{{"target": "role:" + deliveryRole, "delivery": "btw"}},
		}, ruleProjectProducerPerson)
		attempts := settledCommentDeliveries(t, world.raw, comment.ID)
		if len(attempts) != 1 || attempts[0].State != model.DeliveryStateQueued || attempts[0].SessionID != nil || attempts[0].EnvelopeID == nil {
			t.Fatalf("%s's listener-backed role mention was not queued without a session: %+v", project, attempts)
		}
		message := createIssueMessage(t, world.rig.handler, issue, map[string]any{
			"body":   project + " keeps the role's message until its expiry notice.",
			"target": "role:" + deliveryRole, "delivery": "aside",
		}, ruleProjectProducerPerson)
		if attempts := messageAttempts(t, world.raw, message.ID); len(attempts) != 1 || attempts[0].State != model.DeliveryStateQueued || attempts[0].SessionID != "" || attempts[0].EnvelopeID == nil {
			t.Fatalf("%s's listener-backed role message was not queued without a session: %+v", project, attempts)
		}
		var event int64
		if err := world.raw.Pool.QueryRow(t.Context(), `select id from events where type='comment.created' and payload->>'id'=$1`, comment.ID).Scan(&event); err != nil {
			t.Fatal(err)
		}
		world.values["producer"+project+"KeptComment"] = comment.ID
		world.values["producer"+project+"KeptMessage"] = message.ID
		world.values["producer"+project+"RoleEvent"] = strconv.FormatInt(event, 10)
		posts = append(posts, ruleProjectOutboxPost{
			project: project, issue: issue, role: role, deliveryRole: deliveryRole,
			delivery: comment.ID, message: message.ID, event: event,
		})
	}

	stop := startRuleProjectProducerOutbox(t, world, client)
	for i := range posts {
		post := &posts[i]
		post.copy = ruleProjectProducerKeptCopy(t, client, post.role, strconv.FormatInt(post.event, 10), 0)
		for _, delivered := range []listenerwire.DispatchPost{
			{Kind: listenerwire.DispatchPostComment, ID: post.delivery},
			{Kind: listenerwire.DispatchPostMessage, ID: post.message},
		} {
			kept := ruleProjectProducerKeptCopy(t, client, post.deliveryRole, bus.DispatchPostEventID(delivered), 0)
			ruleProjectProducerExpireCopy(t, client, post.deliveryRole, kept)
		}
	}
	stop()

	// Each restart runs the expiry pass immediately under a freshly acquired publisher hold.
	for attempt := 1; attempt <= 3; attempt++ {
		for _, post := range posts {
			ruleProjectProducerExpireCopy(t, client, post.role, post.copy)
		}
		stop := startRuleProjectProducerOutbox(t, world, client)
		for i := range posts {
			post := &posts[i]
			ruleProjectProducerAwaitRows(t, world, post.project+" role expiry "+strconv.Itoa(attempt), `
				select count(*) from outbox_role_copy_expiries
				where event_id=$1 and role=$2 and keep_attempt=$3 and settled_at is not null
			`, 1, post.event, post.role, attempt)
			ruleProjectProducerAwaitRows(t, world, post.project+" kept comment and message delivery expiries", `
				select count(*) from kept_delivery_expiries
				where role=$3 and ((post_kind='comment' and post_id=$1) or (post_kind='message' and post_id=$2))
			`, 2, post.delivery, post.message, post.deliveryRole)
			if attempt < 3 {
				post.copy = ruleProjectProducerKeptCopy(t, client, post.role, strconv.FormatInt(post.event, 10), post.copy.Sequence)
			} else {
				ruleProjectProducerAwaitRows(t, world, post.project+" undelivered note", `
					select count(*) from outbox_role_undelivered_notes
					where event_id=$1 and role=$2 and issue_key=$3 and keeps=3 and reason='expired'
				`, 1, post.event, post.role, post.issue)
			}
		}
		stop()
	}
	for _, post := range posts {
		attempts := settledCommentDeliveries(t, world.raw, post.delivery)
		if len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed || attempts[0].EnvelopeID != nil || attempts[0].SessionID != nil {
			t.Fatalf("%s's real expiry notice did not settle its role delivery: %+v", post.project, attempts)
		}
		if attempts := messageAttempts(t, world.raw, post.message); len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed || attempts[0].EnvelopeID != nil || attempts[0].SessionID != "" {
			t.Fatalf("%s's real expiry notice did not settle its role message: %+v", post.project, attempts)
		}
		world.as(t, ruleProjectProducerPerson, http.MethodPatch, "/api/v1/issues/"+post.issue,
			map[string]any{"route": "session:" + driveSession}, http.StatusOK)
	}
	if err := world.waitReadWork(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func startRuleProjectProducerOutbox(t *testing.T, world *driveWorld, client *bus.Client) func() {
	t.Helper()
	pool, err := world.raw.Pool.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	holders := roles.NewBuckets(client, roles.Windows{})
	worker := outbox.New(outbox.Deps{
		Store: &store.Store{Pool: pool}, Publisher: client, Broker: world.rig.served.deps.Events,
		Listen: pool.Listener, RoleClaims: holders, Sessions: holders, KeptLanes: client,
		PostIssueMessage: world.rig.served.postSystemMessage,
		RefreshListenerRecord: func(ctx context.Context) bool {
			world.rig.served.refreshListenerRecord(ctx)
			return true
		},
	})
	ctx, cancel := context.WithCancel(store.WithSystemWork(t.Context()))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		worker.Run(ctx)
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		testwait.Receive(t, "the producer outbox to stop and release its publisher hold", stopped)
	})
	testcleanup.Add(t, stop)
	return stop
}

func ruleProjectProducerAwaitRows(t *testing.T, world *driveWorld, what, query string, want int, args ...any) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		var count int
		if err := world.raw.Pool.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count, count == want
	})
}

func ruleProjectProducerKeptCopy(t *testing.T, client *bus.Client, role, source string, after uint64) bus.StoredMessage {
	t.Helper()
	return testwait.Until(t, "the real kept copy of "+source+" for "+role, func() (bus.StoredMessage, bool) {
		for sequence := after + 1; ; {
			stored, err := client.NextStoredMessage(t.Context(), bus.KeptRoleSubject(role), sequence)
			if errors.Is(err, natsgo.ErrMsgNotFound) {
				return bus.StoredMessage{}, false
			}
			if err != nil {
				t.Fatal(err)
			}
			var item contracts.Envelope
			if err := json.Unmarshal(stored.Data, &item); err != nil {
				t.Fatal(err)
			}
			if item.SourceEventID == source {
				return stored, true
			}
			sequence = stored.Sequence + 1
		}
	})
}

func ruleProjectProducerExpireCopy(t *testing.T, client *bus.Client, role string, stored bus.StoredMessage) {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatal(err)
	}
	notice := bus.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
		Attempt:   bus.KeptCopyAttempt(stored.MsgID, item.DedupeKey, bus.KeptRoleSubject(role)),
		DedupeKey: item.DedupeKey, Sequence: stored.Sequence,
		KeptAt: stored.Time.UnixMilli(), DroppedAt: stored.Time.Add(time.Hour).UnixMilli(),
	}
	if err := client.PublishKeptCopyExpiry(t.Context(), bus.KeptExpiredSubject(role), notice); err != nil {
		t.Fatal(err)
	}
}

func ruleProjectProducerKeptListener(t *testing.T, fallback http.Handler, client *bus.Client) *httptest.Server {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/producer-"):
			role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
			WriteJSON(w, http.StatusNotFound, map[string]any{"error": "no holder for role " + role, "reason": "unclaimed", "answering": true})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
			var request listenerwire.PublishRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if request.Source != "dispatch" || request.DispatchPost == nil || !bus.ValidDispatchPost(*request.DispatchPost) || request.Keep == nil || !*request.Keep {
				t.Errorf("the real role producer supplied no keepable Dispatch post: %+v", request)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			expectsReply, err := listenerwire.ParseExpectsReply(request.ExpectsReply)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			item := contracts.MessageEnvelope(contracts.Message{
				Source: request.Source, SourceSession: request.SourceSession, Text: request.Message, Payload: request.Payload,
				InReplyTo: deref(request.InReplyTo), Supersedes: deref(request.Supersedes), Urgency: deref(request.Urgency),
				ExpectsReply: expectsReply, ExpiresAt: request.ExpiresAt,
			}, request.Topic, bus.PublishDedupePrefix+request.IdempotencyKey)
			item.SourceEventID = bus.DispatchPostEventID(*request.DispatchPost)
			data, err := json.Marshal(item)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			role := strings.TrimPrefix(request.Topic, contracts.RoleTopicPrefix)
			subject := bus.KeptRoleSubject(role)
			ack, err := client.JS().Publish(subject, data, natsgo.MsgId(bus.KeptMsgID(item.DedupeKey, subject)))
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			stored, err := client.NextStoredMessage(r.Context(), subject, ack.Sequence)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if err := json.Unmarshal(stored.Data, &item); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			WriteJSON(w, http.StatusAccepted, map[string]any{
				"event_id": item.EventID, "kept": true, "kept_until": stored.Time.Add(time.Hour).UnixMilli(),
			})
		default:
			fallback.ServeHTTP(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

type ruleProjectProducerPullRequest struct {
	issue   string
	repo    string
	number  int
	merged  bool
	oweRead bool
}

func seedRuleProjectPullRequestProducers(t *testing.T, world *driveWorld, uri string, client *bus.Client) {
	t.Helper()
	var pulls []ruleProjectProducerPullRequest
	for _, project := range []string{"ACME", "BETA"} {
		prefix := "producer" + project
		repo := "acme/producer-" + strings.ToLower(project)
		world.values[prefix+"Repo"], world.values[prefix+"Number"] = repo, "7701"
		world.values[prefix+"CollisionOldRepo"] = repo + "-old"
		world.values[prefix+"CollisionNewRepo"] = repo + "-new"
		world.values[prefix+"CollisionNumber"] = "7702"
		world.values[prefix+"OwedRepo"] = repo + "-new"
		world.values[prefix+"OwedNumber"] = "7702"
		for _, suffix := range []string{"CollisionOldRepo", "CollisionNewRepo", "Repo"} {
			number, merged, oweRead := 7702, false, suffix == "CollisionNewRepo"
			if suffix == "Repo" {
				number, merged = 7701, true
			}
			pulls = append(pulls, ruleProjectProducerPullRequest{
				issue: world.values[prefix+"Issue"], repo: world.values[prefix+suffix],
				number: number, merged: merged, oweRead: oweRead,
			})
		}
	}
	process := storetest.SecondProcess(t, world.raw)
	author := "octocat"
	priorSettings, settingsErr := delivery.GetSettings(t.Context(), process.Pool)
	switch {
	case errors.Is(settingsErr, delivery.ErrNoSettings):
		if _, err := delivery.PutSettings(t.Context(), process.Pool, delivery.DeliverySettings{
			DeployRepo: "acme/producer-deploy", DeployWorkflowPath: ".github/workflows/deploy.yml",
			ProductionJobNames: []string{"production"}, PRChecksWorkflowPath: ".github/workflows/checks.yml",
			PopulationAuthors: []string{author},
		}, model.Actor{Kind: "system", ID: "producer-fixture"}); err != nil {
			t.Fatal(err)
		}
	case settingsErr != nil:
		t.Fatal(settingsErr)
	case len(priorSettings.PopulationAuthors) > 0:
		author = priorSettings.PopulationAuthors[0]
	default:
		withAuthor := priorSettings
		withAuthor.PopulationAuthors = []string{author}
		if _, err := delivery.PutSettings(t.Context(), process.Pool, withAuthor, model.Actor{Kind: "system", ID: "producer-fixture"}); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := delivery.PutSettings(t.Context(), process.Pool, priorSettings, model.Actor{Kind: "system", ID: "producer-fixture"}); err != nil {
				t.Errorf("restore delivery settings: %v", err)
			}
		}()
	}
	github := ruleProjectProducerGitHub(t, pulls, author)
	callers, err := process.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(store.WithSystemWork(t.Context()))
	stop, err := delivery.StartIntakes(ctx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{uri}, bustest.AnsweredOnTheWallClock(t, bus.WithName(name), bus.WithWriteDeadline(delivery.IntakeWriteDeadline))...)
	}, process.Pool, leases, github, world.rig.served.deps.Events, nil, nil, world.rig.served.deps.Attributor, nil, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	finish := sync.OnceFunc(func() { cancel(); stop() })
	testcleanup.Add(t, finish)
	defer finish()
	testwait.Until(t, "the real GitHub intake to bind its durable", func() (string, bool) {
		info, err := client.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("push_bound=%t", info.PushBound), info.PushBound
	})
	for _, pull := range pulls {
		world.as(t, ruleProjectProducerPerson, http.MethodPatch, "/api/v1/issues/"+pull.issue,
			map[string]any{"repo": pull.repo}, http.StatusOK)
		fields := map[string]string{
			"kind": "pr", "action": "opened", "repo": pull.repo, "number": strconv.Itoa(pull.number),
			"author": author, "title": pull.issue + " producer pull request", "body": "Dispatch: " + pull.issue,
			"head_sha": strings.Repeat("a", 40), "head_ref": "feature/" + pull.issue,
			"head_repo": pull.repo, "base_ref": "main", "state": "open", "merged": "false",
			"url":        fmt.Sprintf("https://github.com/%s/pull/%d", pull.repo, pull.number),
			"updated_at": "2026-06-01T12:00:00Z",
		}
		if pull.merged {
			fields["action"], fields["state"], fields["merged"] = "closed", "closed", "true"
			fields["merged_at"], fields["merge_commit_sha"] = "2026-06-01T12:00:00Z", strings.Repeat("b", 40)
		}
		ruleProjectProducerPublishPull(t, client, fields)
		ruleProjectProducerAwaitRows(t, world, pull.repo+"'s attributed real head", `
			select count(*) from pull_request_heads where repo=$1 and number=$2 and issue_key=$3
		`, 1, pull.repo, pull.number, pull.issue)
		if pull.merged {
			ruleProjectProducerAwaitRows(t, world, pull.repo+"'s completed delivery row", `
				select count(*) from delivery_pull_requests where repo=$1 and number=$2 and issue_key=$3 and not partial
			`, 1, pull.repo, pull.number, pull.issue)
		}
		if pull.oweRead {
			// No current server writer sets pull_request_heads.github_read_at
			// (.changes/unreleased/utf8-database-guard-Changed-20261130-133725.yaml:8-13),
			// so stage external freshness on the real Intake head and drive a real Intake
			// edit to fire pull_request_heads_unread_write and insert pull_request_reads_owed.
			tag, err := world.raw.Pool.Exec(t.Context(), `
				update pull_request_heads set github_read_at = clock_timestamp()
				where repo = $1 and number = $2 and issue_key = $3
			`, pull.repo, pull.number, pull.issue)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("stage external freshness on %s#%d: rows=%d err=%v", pull.repo, pull.number, tag.RowsAffected(), err)
			}
			var staged int
			if err := world.raw.Pool.QueryRow(t.Context(), `
				select count(*) from pull_request_reads_owed where repo = $1 and number = $2
			`, pull.repo, pull.number).Scan(&staged); err != nil || staged != 0 {
				t.Fatalf("staging freshness on %s#%d owed %d reads before the real edit: %v", pull.repo, pull.number, staged, err)
			}
			edited := map[string]string{
				"kind": "pr", "action": "edited", "repo": pull.repo, "number": strconv.Itoa(pull.number),
				"author": author, "title": pull.issue + " producer pull request edited", "body": "Dispatch: " + pull.issue,
				"head_sha": strings.Repeat("a", 40), "head_ref": "feature/" + pull.issue,
				"head_repo": pull.repo, "base_ref": "main", "state": "open", "merged": "false",
				"url":        fmt.Sprintf("https://github.com/%s/pull/%d", pull.repo, pull.number),
				"updated_at": "2026-06-01T12:00:01Z",
			}
			ruleProjectProducerPublishPull(t, client, edited)
			ruleProjectProducerAwaitRows(t, world, pull.repo+"'s trigger-owed pull request read", `
				select count(*) from pull_request_reads_owed where repo=$1 and number=$2 and reason='failure'
			`, 1, pull.repo, pull.number)
			var unread bool
			if err := world.raw.Pool.QueryRow(t.Context(), `
				select github_read_at is null from pull_request_heads where repo=$1 and number=$2 and issue_key=$3
			`, pull.repo, pull.number, pull.issue).Scan(&unread); err != nil || !unread {
				t.Fatalf("%s#%d did not clear external freshness on real edit: unread=%t err=%v", pull.repo, pull.number, unread, err)
			}
		}
	}
}

func ruleProjectProducerPublishPull(t *testing.T, client *bus.Client, fields map[string]string) {
	t.Helper()
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	owner, repo, _ := strings.Cut(fields["repo"], "/")
	id := uuid.NewString()
	stored, err := client.PublishAckWithin(t.Context(), contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, DedupeKey: id,
		Topic:   contracts.GithubResourceSubject(owner, repo, "pr", fields["number"]),
		Payload: string(payload), TraceID: id, IssuedAt: time.Now().Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the real intake to acknowledge "+fields["repo"]+"#"+fields["number"], func() (string, bool) {
		info, err := client.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("ack_floor=%d pending=%d", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= stored.Sequence && info.NumAckPending == 0
	})
}

func ruleProjectProducerGitHub(t *testing.T, pulls []ruleProjectProducerPullRequest, author string) *githubapp.Client {
	t.Helper()
	byRepo := make(map[string]ruleProjectProducerPullRequest, len(pulls))
	for _, pull := range pulls {
		byRepo[pull.repo] = pull
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		if _, ok := byRepo[repo]; !ok {
			githubtest.Unexpected(t, w, r)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"id": 759, "permissions": map[string]string{"contents": "read", "pull_requests": "read"}})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusCreated, map[string]any{"token": "ghs_producer_fixture", "expires_at": time.Now().Add(pastTheRun).Format(time.RFC3339)})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		pull, ok := byRepo[r.PathValue("owner")+"/"+r.PathValue("repo")]
		if !ok || r.PathValue("number") != strconv.Itoa(pull.number) {
			githubtest.Unexpected(t, w, r)
			return
		}
		answer := map[string]any{
			"number": pull.number, "title": pull.issue + " producer pull request", "body": "Dispatch: " + pull.issue,
			"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", pull.repo, pull.number),
			"user":     map[string]string{"login": author}, "labels": []map[string]string{{"name": "non-task"}},
			"created_at": "2026-05-31T12:00:00Z", "updated_at": "2026-06-01T12:00:00Z", "state": "closed", "merged": true,
			"merged_at": "2026-06-01T12:00:00Z", "merge_commit_sha": strings.Repeat("b", 40), "additions": 3, "deletions": 1,
			"head": map[string]any{"sha": strings.Repeat("a", 40), "ref": "feature/" + pull.issue, "repo": map[string]string{"full_name": pull.repo}},
			"base": map[string]any{"ref": "main", "repo": map[string]bool{"archived": false}},
		}
		WriteJSON(w, http.StatusOK, answer)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		pull, ok := byRepo[r.PathValue("owner")+"/"+r.PathValue("repo")]
		if !ok || r.PathValue("number") != strconv.Itoa(pull.number) {
			githubtest.Unexpected(t, w, r)
			return
		}
		WriteJSON(w, http.StatusOK, []map[string]any{{"sha": strings.Repeat("a", 40), "commit": map[string]any{
			"message":   pull.issue + " producer change\n\nOmp-Session: " + driveSession,
			"author":    map[string]string{"date": "2026-05-31T12:00:00Z"},
			"committer": map[string]string{"date": "2026-05-31T12:00:00Z"},
		}}})
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern == "" {
			githubtest.Unexpected(t, w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}})
	_, pem := githubapptest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.producer", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func init() {
	ruleProjectProducerFamilies["outbox_delivery"] = ruleProjectProducerFamily{
		Tables: map[string]string{
			"comment_deliveries":            "POST issue comments -> writeComment (request viewer); system mention-sender lanes -> completeCommentDelivery/settleDeliveryAttempt (post owner lock)",
			"comment_mentions":              "POST issue comments -> writeComment's mention ledger (request viewer)",
			"comment_fallback_copies":       "outbox.Run -> destinations.leftTo -> holdFallbackCopy, with the real mention sender held on its session lane past its claim lease",
			"kept_delivery_expiries":        "outbox.Run -> recordKeptExpiry -> settleKeptDelivery -> settleKeptDeliveryAttempts -> store.RecordKeptDeliveryExpiry (publisher hold, system store and post owner lock)",
			"outbox_role_copy_expiries":     "outbox.Run -> readKeptExpiries -> recordKeptExpiry -> recordExpiry, from notices of real stream-stored route copies (system store, publisher hold)",
			"outbox_role_undelivered_notes": "outbox.Run -> recordExpiry -> endRoleDelivery -> appendUndelivered -> noteUndelivered after three real keeps (system store, publisher hold and event owner lock)",
			"event_write_ids":               "POST /api/v2/issues/{key}/status-writes -> createIssueStatusWrite -> writeIssue -> queueWriteID (person request viewer and issue owner lock)",
			"delivery_pull_requests":        "delivery.StartIntakes -> Intake.Run -> handlePullRequestEnvelope -> completePullRequest -> UpsertPullRequest, from a real NATS merge and controlled GitHub reads (system store)",
			"pull_request_heads":            "delivery.StartIntakes -> Intake.Run -> recordPullRequestHead -> UpsertPullRequestHead, including same-number old/new repository twins (system store and attribution broker)",
			"pull_request_reads_owed":       "delivery.StartIntakes -> Intake.Run -> recordPullRequestHead -> UpsertPullRequestHead edit over staged external github_read_at -> pull_request_heads_unread_write trigger (no server writer currently sets github_read_at: .changes/unreleased/utf8-database-guard-Changed-20261130-133725.yaml:8-13)",
		},
		Seed: seedRuleProjectOutboxProducers,
	}
}
