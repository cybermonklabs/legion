//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func previousReleaseReview(t *testing.T, ctx context.Context, tx pgx.Tx, broker *events.Broker, artifact model.Artifact, version int, state string, reason *string) (string, model.Event) {
	t.Helper()
	actor := model.Actor{Kind: "user", ID: "alice"}
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("encode the review actor: %v", err)
	}
	var reviewID string
	if err := tx.QueryRow(ctx, `
		insert into artifact_reviews (artifact_id, version, state, actor, reason, ask_id)
		values ($1, $2, $3, $4, $5, $6)
		returning id::text`, artifact.ID, version, state, actorJSON, reason, nil).Scan(&reviewID); err != nil {
		t.Fatalf("insert the previous release's review: %v", err)
	}
	return reviewID, appendPreviousReleaseReviewEvent(t, ctx, tx, broker, artifact, version, state, reason)
}

func appendPreviousReleaseReviewEvent(t *testing.T, ctx context.Context, tx pgx.Tx, broker *events.Broker, artifact model.Artifact, version int, state string, reason *string) model.Event {
	t.Helper()
	actor := model.Actor{Kind: "user", ID: "alice"}
	eventType := "artifact.approved"
	if state == "changes_requested" {
		eventType = "artifact.changes_requested"
	}
	event := model.Event{IssueKey: artifact.IssueKey, Type: eventType, Actor: actor, Payload: model.ArtifactReviewEventPayload{
		ArtifactID: artifact.ID, Name: artifact.Name, Version: version, Actor: actor, Reason: reason,
	}}
	if artifact.IssueKey == nil {
		event.ArtifactID = &artifact.ID
	}
	appended, err := broker.Append(ctx, tx, event)
	if err != nil {
		t.Fatalf("append the previous release's %s: %v", eventType, err)
	}
	return appended
}

func releaseBeforeCarriesVersionReview(t *testing.T, ctx context.Context, tx pgx.Tx, broker *events.Broker, artifact model.Artifact, version int, state string, actor model.Actor, reason *string) string {
	t.Helper()
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("encode the review actor: %v", err)
	}
	id := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		insert into artifact_reviews (id, artifact_id, version, state, kind, actor, reason, ask_id)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`, id, artifact.ID, version, state, docs.ReviewKindPerson, actorJSON, reason, nil); err != nil {
		t.Fatalf("insert the release before's review: %v", err)
	}
	eventType := "artifact.approved"
	if state == "changes_requested" {
		eventType = "artifact.changes_requested"
	}
	event := model.Event{IssueKey: artifact.IssueKey, Type: eventType, Actor: actor, Payload: model.ArtifactReviewEventPayload{
		ArtifactID: artifact.ID, Name: artifact.Name, Version: version, Kind: docs.ReviewKindPerson, Actor: actor, Reason: reason,
	}}
	if artifact.IssueKey == nil {
		event.ArtifactID = &artifact.ID
	}
	if _, err := broker.Append(ctx, tx, event); err != nil {
		t.Fatalf("append the release before's %s: %v", eventType, err)
	}
	if _, err := tx.Exec(ctx, `
		update events set payload = payload - 'carries_version' || jsonb_build_object(
			'content_sha256', review.content_sha256,
			'content_sha256_source', review.content_sha256_source)
		from artifact_reviews review
		where review.id = $1 and events.id = `+store.LatestEventID, id); err != nil {
		t.Fatalf("record the release before's digest on %s: %v", eventType, err)
	}
	if _, err := tx.Exec(ctx, `
		update artifact_reviews set event_seq = (select seq from events where id = `+store.LatestEventID+`)
		where id = $1`, id); err != nil {
		t.Fatalf("record the sequence of the release before's %s: %v", eventType, err)
	}
	return id
}

func reviewEventSeq(t *testing.T, database *store.Store, reviewID string) int64 {
	t.Helper()
	var seq int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(event_seq, 0) from artifact_reviews where id = $1`, reviewID).Scan(&seq); err != nil {
		t.Fatalf("read review %s's sequence: %v", reviewID, err)
	}
	return seq
}

func TestAReviewThePreviousReleaseWritesDuringARolloutReadsAsTheNewest(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"issue document", "project document"} {
		for _, order := range []struct {
			name          string
			first, second string
		}{
			{name: "changes requested by an old pod after an approval", first: "approved", second: "changes_requested"},
			{name: "approval by an old pod after a changes request", first: "changes_requested", second: "approved"},
		} {
			t.Run(owner+"/"+order.name, func(t *testing.T) {
				handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
				var artifact model.Artifact
				if owner == "issue document" {
					issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Rolling review", "A spec")
					artifact = apitest.DecodeBody[model.Artifact](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID, nil, "alice"))
				} else {
					if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
						"key": "PLAN", "name": "Plans",
					}, "alice"); created.Code != http.StatusCreated {
						t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
					}
					artifact = testserver.CreateProjectDocument(t, handler, "PLAN", "Rolling plan", "A plan")
					if artifact.IssueKey != nil {
						t.Fatalf("project document belongs to issue %s", *artifact.IssueKey)
					}
				}
				ctx := context.Background()

				body := map[string]any{"state": order.first}
				if order.first == "changes_requested" {
					body["reason"] = "Name the rollback path."
				}
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact.ID+"/reviews", body, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("review as this release: status=%d body=%s", response.Code, response.Body.String())
				}
				first := apitest.DecodeBody[model.ArtifactReview](t, response)
				if reviewEventSeq(t, database, first.ID) == 0 {
					t.Fatalf("this release's review carries no sequence")
				}

				var reason *string
				if order.second == "changes_requested" {
					reason = new("And name who runs the restore.")
				}
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the previous release's review: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				reviewID, event := previousReleaseReview(t, ctx, tx, deps.Events, artifact, first.Version, order.second, reason)
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the previous release's review: %v", err)
				}

				type sequencedRead struct {
					Approval struct {
						State string `json:"state"`
						Seq   *int64 `json:"seq"`
					} `json:"approval"`
				}
				got := apitest.DecodeBody[sequencedRead](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifact.ID, nil, "alice"))
				if got.Approval.State != order.second || got.Approval.Seq == nil || *got.Approval.Seq != int64(event.Seq) {
					readSeq := "none"
					if got.Approval.Seq != nil {
						readSeq = strconv.FormatInt(*got.Approval.Seq, 10)
					}
					t.Errorf("approval reads %s at sequence %s, want %s, the old pod's newer review (sequence %d)",
						got.Approval.State, readSeq, order.second, event.Seq)
				}
				if seq := reviewEventSeq(t, database, reviewID); seq != int64(event.Seq) {
					t.Errorf("the previous release's review sequence = %d (0 is none), want its event's %d", seq, event.Seq)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestACarriedApprovalIsRecordedAsACarryWhenThePreviousReleaseWritesIt(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A carry the release before writes", "A spec")
	spec := issue.PrimaryArtifactID
	apitest.ReviewDocument(t, handler, spec, "alice", "approved", "")
	apitest.ReviseDocument(t, handler, spec, "A spec", "A second spec", 2)
	apitest.ReviewDocument(t, handler, spec, "bob", "approved", "")
	apitest.ReviseDocument(t, handler, spec, "A second spec", "A third spec", 3)
	artifact := apitest.DecodeBody[model.Artifact](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+spec, nil, "alice"))
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice", Proven: true}
	carriesOne, carriesTwo := apitest.RestoreSentence(1), apitest.RestoreSentence(2)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reviews' transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows := []struct {
		name, id, carries string
	}{
		{name: "(a) the release before's whole sentence naming alice's approval", carries: "1",
			id: releaseBeforeCarriesVersionReview(t, ctx, tx, deps.Events, artifact, 3, "approved", alice, &carriesOne)},
		{name: "(b) the release before's approval with no reason", carries: "null",
			id: releaseBeforeCarriesVersionReview(t, ctx, tx, deps.Events, artifact, 3, "approved", alice, nil)},
		{name: "(c) the release before's whole sentence naming bob's approval alone", carries: "null",
			id: releaseBeforeCarriesVersionReview(t, ctx, tx, deps.Events, artifact, 3, "approved", alice, &carriesTwo)},
	}
	own, _, err := apitest.WriteReviewInTx(ctx, tx, deps.Events, artifact, 3, "approved", docs.ReviewKindPerson, alice, &carriesOne, nil)
	if err != nil {
		t.Fatalf("write this release's review: %v", err)
	}
	rows = append(rows, struct{ name, id, carries string }{name: "this release's insert naming carries_version null", id: own.ID, carries: "null"})
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reviews: %v", err)
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+spec+"/reviews", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list reviews: status=%d body=%s", listed.Code, listed.Body.String())
	}
	served := map[string]map[string]json.RawMessage{}
	for _, review := range apitest.DecodeBody[[]map[string]json.RawMessage](t, listed) {
		id, err := strconv.Unquote(string(review["id"]))
		if err != nil {
			t.Fatalf("read a served review's id %s: %v", review["id"], err)
		}
		served[id] = review
	}
	for _, row := range rows {
		review, found := served[row.id]
		if !found {
			t.Fatalf("%s: the reviews read lists no review %s: %s", row.name, row.id, listed.Body.String())
		}
		if got := apitest.CarriesVersionOf(t, row.name, review); got != row.carries {
			t.Errorf("%s reads carries_version %s, want %s", row.name, got, row.carries)
		}
	}
}

func TestTheReviewSequenceTriggerTouchesOnlyItsOwnTransactionsReview(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Concurrent reviews", "A spec")
	artifact := apitest.DecodeBody[model.Artifact](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID, nil, "alice"))
	ctx := context.Background()
	reason := new("Name the rollback path.")
	actorJSON := `{"kind":"user","id":"alice"}`

	var bare string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifact_reviews (artifact_id, version, state, actor, reason)
		values ($1, 1, 'changes_requested', $2, $3) returning id::text`, artifact.ID, actorJSON, reason).Scan(&bare); err != nil {
		t.Fatalf("insert a review with no event: %v", err)
	}

	earlier, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the earlier review: %v", err)
	}
	defer func() { _ = earlier.Rollback(ctx) }()
	var earlierID string
	if err := earlier.QueryRow(ctx, `
		insert into artifact_reviews (artifact_id, version, state, actor, reason)
		values ($1, 1, 'changes_requested', $2, $3) returning id::text`, artifact.ID, actorJSON, reason).Scan(&earlierID); err != nil {
		t.Fatalf("insert the earlier review: %v", err)
	}

	later, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the later review: %v", err)
	}
	defer func() { _ = later.Rollback(ctx) }()
	laterID, laterEvent := previousReleaseReview(t, ctx, later, deps.Events, artifact, 1, "changes_requested", reason)
	if err := later.Commit(ctx); err != nil {
		t.Fatalf("commit the later review: %v", err)
	}

	earlierEvent := appendPreviousReleaseReviewEvent(t, ctx, earlier, deps.Events, artifact, 1, "changes_requested", reason)
	if err := earlier.Commit(ctx); err != nil {
		t.Fatalf("commit the earlier review: %v", err)
	}

	if seq := reviewEventSeq(t, database, laterID); seq != int64(laterEvent.Seq) {
		t.Errorf("the later review's sequence = %d (0 is none), want its own event's %d", seq, laterEvent.Seq)
	}
	if seq := reviewEventSeq(t, database, earlierID); seq != int64(earlierEvent.Seq) {
		t.Errorf("the earlier review's sequence = %d (0 is none), want its own event's %d", seq, earlierEvent.Seq)
	}
	if seq := reviewEventSeq(t, database, bare); seq != 0 {
		t.Errorf("a review whose transaction appended no event took sequence %d from another transaction", seq)
	}
}

func TestTheReviewSequenceTriggerTakesNoEventOfATransactionStartedAtTheSameMoment(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Same moment", "A spec")
	artifact := apitest.DecodeBody[model.Artifact](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID, nil, "alice"))
	ctx := context.Background()

	other, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other transaction: %v", err)
	}
	defer func() { _ = other.Rollback(ctx) }()
	otherEvent := appendPreviousReleaseReviewEvent(t, ctx, other, deps.Events, artifact, 1, "approved", nil)
	if err := other.Commit(ctx); err != nil {
		t.Fatalf("commit the other transaction: %v", err)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the review's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var start time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&start); err != nil {
		t.Fatalf("read the review's transaction start: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update events set created_at = $2 where id = $1`, otherEvent.ID, start); err != nil {
		t.Fatalf("give the other event this transaction's start: %v", err)
	}
	reviewID, event := previousReleaseReview(t, ctx, tx, deps.Events, artifact, 1, "approved", nil)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the review: %v", err)
	}
	if seq := reviewEventSeq(t, database, reviewID); seq != int64(event.Seq) {
		t.Errorf("the review's sequence = %d (0 is none), want its own event's %d, not the other transaction's %d",
			seq, event.Seq, otherEvent.Seq)
	}
}

func TestTheReviewSequenceTriggerReadsItsTransactionsSavepoints(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Savepoints", "A spec")
	artifact := apitest.DecodeBody[model.Artifact](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID, nil, "alice"))
	ctx := context.Background()
	reason := new("Name the rollback path.")

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reviews' transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	released, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("open the first savepoint: %v", err)
	}
	firstID, firstEvent := previousReleaseReview(t, ctx, released, deps.Events, artifact, 1, "changes_requested", reason)
	if err := released.Commit(ctx); err != nil {
		t.Fatalf("release the first savepoint: %v", err)
	}
	discarded, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("open the second savepoint: %v", err)
	}
	appendPreviousReleaseReviewEvent(t, ctx, discarded, deps.Events, artifact, 1, "changes_requested", reason)
	if err := discarded.Rollback(ctx); err != nil {
		t.Fatalf("roll the second savepoint back: %v", err)
	}
	secondID, secondEvent := previousReleaseReview(t, ctx, tx, deps.Events, artifact, 1, "changes_requested", reason)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reviews: %v", err)
	}
	if seq := reviewEventSeq(t, database, firstID); seq != int64(firstEvent.Seq) {
		t.Errorf("the savepoint's review sequence = %d (0 is none), want its event's %d", seq, firstEvent.Seq)
	}
	if seq := reviewEventSeq(t, database, secondID); seq != int64(secondEvent.Seq) {
		t.Errorf("the second review's sequence = %d (0 is none), want its event's %d", seq, secondEvent.Seq)
	}
}
