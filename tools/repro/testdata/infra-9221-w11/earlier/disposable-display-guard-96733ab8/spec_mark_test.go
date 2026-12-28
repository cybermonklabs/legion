package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func addSpecWriter(t *testing.T, r settleRig, build string, capable bool) {
	t.Helper()
	seedExec(t, r.database, "register a live writer", `with live as (
		insert into server_processes (instance,commit,signing_keys,heartbeat_at,owner_lock_protocol)
		values (gen_random_uuid(),$1,'{fingerprint}',now(),$2) returning instance
	) insert into server_process_spec_query_heads (instance) select instance from live where $3`, build, store.OwnerLockProtocol, capable)
}

func markAs(t *testing.T, r settleRig, as sender, status int, code string) {
	t.Helper()
	response := as(http.MethodPost, "/api/v2/issues/"+r.issue.Key+"/requirements-as-nodes", map[string]any{})
	if response.Code != status || !strings.Contains(response.Body.String(), code) {
		t.Fatalf("mark: got %d %s, want %d %q", response.Code, response.Body, status, code)
	}
}

func TestTheMarkWaitsForEveryBuildToHoldTheHeadLock(t *testing.T) {
	t.Parallel()
	r := guardedSpecRig(t)
	path := "/api/v1/issues/" + r.issue.Key
	verification := uploadDocument(t, r.handler, path, "verification.md", "Do not lose the verification.\n")
	plan := uploadDocument(t, r.handler, path, "plan.md", "Do not lose the plan.\n")
	if verification.Artifact.ID == "" || plan.Artifact.ID == "" || verification.Artifact.ID == plan.Artifact.ID {
		t.Fatal("expected two distinct legacy documents")
	}
	markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	addSpecWriter(t, r, "old", false)
	markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
	seedExec(t, r.database, "let the old writer lapse", `update server_processes set heartbeat_at=now()-interval '1 day' where commit='old'`)
	markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
	seedExec(t, r.database, "drain the old writer", `delete from server_processes where commit='old'`)
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	for _, version := range []string{"v1", "v2"} {
		response := r.asAlice(http.MethodGet, "/api/"+version+"/issues/"+r.issue.Key, nil)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"requirements_as_nodes":true`) {
			t.Fatalf("%s issue lost the mark: %d %s", version, response.Code, response.Body)
		}
		issue := decodeBody[struct {
			Verification string `json:"verification_artifact_id"`
			Plan         string `json:"plan_artifact_id"`
		}](t, response)
		if issue.Verification != verification.Artifact.ID || issue.Plan != plan.Artifact.ID {
			t.Fatalf("%s changed the document IDs after marking: %+v", version, issue)
		}
	}
	var count int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind='issue' and from_id=$1
		and kind='requirements_as_nodes' and to_kind='value' and to_id='true' and asserted`, r.issue.Key).Scan(&count); err != nil || count != 1 {
		t.Fatalf("mark persisted %d times: %v", count, err)
	}
}

func TestOnlyAPersonMarksAnIssueWithNoBlocks(t *testing.T) {
	t.Parallel()
	r := guardedSpecRig(t)
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	markAs(t, r, r.asFirst, http.StatusForbidden, "")
	path := "/api/v1/issues/" + r.issue.Key
	uploadDocument(t, r.handler, path, "spec.md", twoRequirements)
	markAs(t, r, r.asAlice, http.StatusConflict, "ISSUE_HOLDS_REQUIREMENT_BLOCKS")
	uploadDocument(t, r.handler, path, "spec.md", "The alternatives stay in this memo.\n")
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
}

func TestANewRequirementOrCheckBlockIsRefusedOnAMarkedIssue(t *testing.T) {
	t.Parallel()
	r := guardedSpecRig(t)
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	ref := "dispatch://" + r.issue.Key + "/spec#b-r1"
	path := "/api/v1/issues/" + r.issue.Key + "/artifacts"
	for kind, content := range map[string]string{
		"requirement": twoRequirements,
		"check":       checkServing("c1", ref),
	} {
		res := r.asAlice(http.MethodPost, path, map[string]string{"name": "notes.md", "content": content})
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "REQUIREMENT_IS_A_NODE") ||
			!strings.Contains(res.Body.String(), "dispatch "+kind) {
			t.Fatalf("introduce %s block: %d %s", kind, res.Code, res.Body)
		}
	}
	memo := r.asAlice(http.MethodPost, path, map[string]string{"name": "notes.md", "content": "Ordinary prose.\n"})
	requireTaken(t, "a marked issue keeps its memos", memo, http.StatusCreated)
}

func announceSpecWriter(t *testing.T, r settleRig, build string) {
	t.Helper()
	seedExec(t, r.database, "announce a fleet agreement", `insert into server_build_announcements (commit) values ($1)`, build)
}

func TestAnnouncementsAloneCannotProveAgreement(t *testing.T) {
	t.Parallel()
	for _, historical := range []bool{false, true} {
		r := guardedSpecRig(t)
		if historical {
			earlier, err := processes.Register(t.Context(), r.database.Pool, processes.Instance{
				Commit: "earlier-capable", SigningKeys: []string{"fingerprint"},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			announceSpecWriter(t, r, "earlier-capable")
			if err := earlier.Deregister(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		announceSpecWriter(t, r, "new")
		addSpecWriter(t, r, "new", true)
		if !historical {
			addSpecWriter(t, r, "old", false)
		}
		var rows int
		var allNew bool
		if err := r.database.Pool.QueryRow(t.Context(), `select count(*),bool_and(commit='new') from server_build_announcements`).Scan(&rows, &allNew); err != nil || rows == 0 || allNew == historical {
			t.Fatalf("announcement control with historical=%v read %d rows, all new=%v, err=%v", historical, rows, allNew, err)
		}
		t.Logf("earlier capable build=%t, announcements=%d, all current=%t", historical, rows, allNew)
		if historical {
			markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
		} else {
			markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
		}
		var kept int
		if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from server_build_announcements`).Scan(&kept); err != nil || rows != kept {
			t.Fatalf("announcement history lost: %d, want %d: %v", kept, rows, err)
		}
	}
}

func TestMarkDoesNotRaceTheAnnouncementWriter(t *testing.T) {
	t.Parallel()
	r := guardedSpecRig(t)
	ctx := t.Context()
	registration, err := processes.Register(ctx, r.database.Pool, processes.Instance{
		Commit: "new", SigningKeys: []string{"fingerprint"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer registration.Deregister(ctx)
	announceSpecWriter(t, r, "new")
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, processes.AnnounceLock); err != nil {
		t.Fatal(err)
	}
	markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	check := writeAuthoredCheck(t, r.handler, r.issue.Key, nil)
	for _, path := range []string{"/api/v1/issues/" + r.issue.Key + "/results", "/api/v2/issues/" + r.issue.Key + "/checks"} {
		res := r.asAlice(http.MethodGet, path, nil)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), check) || !strings.Contains(res.Body.String(), `"verification_artifact_id":""`) {
			t.Errorf("marked check absent at %s: %d %s", path, res.Code, res.Body)
		}
	}
}

func TestMarkRefusesAnIncompleteOrStaleFleet(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"missing census", "no agreement", "missing capability", "stale census", "stale peer", "unstamped", "mixed capable", "outdated agreement"} {
		t.Run(kind, func(t *testing.T) {
			r := guardedSpecRig(t)
			if kind != "no agreement" {
				announceSpecWriter(t, r, "new")
			}
			if kind != "missing census" {
				addSpecWriter(t, r, "new", kind != "missing capability")
			}
			switch kind {
			case "stale census", "stale peer":
				seedExec(t, r.database, "let the registration lapse", `update server_processes set heartbeat_at=now()-interval '1 hour'`)
				if kind == "stale peer" {
					addSpecWriter(t, r, "new", true)
				}
			case "unstamped":
				addSpecWriter(t, r, "", true)
			case "mixed capable":
				addSpecWriter(t, r, "other", true)
			case "outdated agreement":
				announceSpecWriter(t, r, "old")
			}
			markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
			var marked bool
			if err := r.database.Pool.QueryRow(t.Context(), `select exists (select from graph_tuples where from_id=$1 and kind='requirements_as_nodes')`, r.issue.Key).Scan(&marked); err != nil || marked {
				t.Fatalf("refused mark persisted: %v %v", marked, err)
			}
		})
	}
}

func TestARegistrationRacingTheMarkCannotBypassAgreement(t *testing.T) {
	t.Parallel()
	r := guardedSpecRig(t)
	ctx := t.Context()
	announceSpecWriter(t, r, "new")
	registration, err := processes.Register(ctx, r.database.Pool, processes.Instance{Commit: "new", SigningKeys: []string{"fingerprint"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer registration.Deregister(ctx)
	start, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer start.Rollback(ctx)
	if err := processes.LockRegistry(ctx, start); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := start.QueryRow(ctx, `insert into server_processes (instance,commit,signing_keys,owner_lock_protocol)
		values (gen_random_uuid(),'old','{fingerprint}',$1) returning instance::text`, store.OwnerLockProtocol).Scan(&id); err != nil {
		t.Fatal(err)
	}
	answered := make(chan int, 1)
	go func() {
		answered <- r.asAlice(http.MethodPost, "/api/v2/issues/"+r.issue.Key+"/requirements-as-nodes", map[string]any{}).Code
	}()
	testwait.UntilBeforeAnswer(t, "the mark to wait for the admission", "mark", answered, func() (bool, bool) {
		var waits bool
		err := start.QueryRow(ctx, `select exists (select from pg_locks where locktype='advisory' and not granted and pg_backend_pid()=any(pg_blocking_pids(pid)))`).Scan(&waits)
		return waits, err == nil && waits
	})
	if err := start.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the mark after admission", answered); got != http.StatusServiceUnavailable {
		t.Fatalf("racing admission was missed: %d", got)
	}
	seedExec(t, r.database, "drain the old process", `delete from server_processes where instance=$1`, id)
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	for _, returning := range []bool{false, true} {
		_, err := r.database.Pool.Exec(ctx, `insert into server_processes (instance,commit,signing_keys,owner_lock_protocol)
			values (case when $1 then $2::uuid else gen_random_uuid() end,'old','{fingerprint}',$3)
			on conflict (instance) do update set heartbeat_at=now()`, returning, id, store.OwnerLockProtocol)
		var refusal *pgconn.PgError
		if !errors.As(err, &refusal) || refusal.Code != "23514" || !strings.Contains(refusal.Message, "spec-query-heads") {
			t.Errorf("rollback writer after the mark, rejoining=%t: %v", returning, err)
		}
	}
	peer, err := processes.Register(ctx, r.database.Pool, processes.Instance{Commit: "next", SigningKeys: []string{"fingerprint"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.Deregister(ctx); err != nil {
		t.Fatal(err)
	}
}

func markedSpecRig(t *testing.T) settleRig {
	t.Helper()
	r := guardedSpecRig(t)
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	return r
}

func TestAnApprovalBindsTheSnapshotThePersonReviewed(t *testing.T) {
	t.Parallel()
	r := markedSpecRig(t)
	source := conversationSource(t, r, true)
	createConversationNode(t, r, r.asAlice, requirementFrom(source))
	proposal := createConversationNode(t, r, r.asFirst, requirementFrom(source)).Nodes[0]
	before := currentSpecification(t, r)
	request := r.asFirst(http.MethodPost, "/api/v1/artifacts/"+r.issue.PrimaryArtifactID+"/approval-requests", map[string]any{})
	requireTaken(t, "request approval of this revision", request, http.StatusCreated)
	ask := decodeBody[struct{ Ask struct{ ID, Question string } }](t, request).Ask
	if !strings.Contains(ask.Question, before.Digest) {
		t.Errorf("approval request lacks the reviewed digest: %s", ask.Question)
	}
	uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue.Key, "spec.md", "Later memo words.\n")
	requireTaken(t, "settle after the request", r.asAlice(http.MethodPost, statePath(r.issue.Key, proposal.Address, "settle"), nil), http.StatusOK)
	answered := r.asAlice(http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{"selected": []string{"Approve"}})
	requireTaken(t, "approve what the request showed", answered, http.StatusOK)
	var revision *int64
	var digest *string
	if err := r.database.Pool.QueryRow(t.Context(), `select query_revision,content_sha256 from artifact_reviews where ask_id=$1`, ask.ID).Scan(&revision, &digest); err != nil || revision == nil || *revision != before.Revision || digest == nil || *digest != before.Digest {
		t.Errorf("the review did not keep the requested revision and digest: %v %v %v", revision, digest, err)
	}
	if got := readApproval(t, r.handler, r.issue.PrimaryArtifactID).Approval.State; got != "stale" {
		t.Errorf("a later settle was approved: %s", got)
	}
}

func TestAReviewWithNoRequestAtAnOldRevisionIsRefused(t *testing.T) {
	t.Parallel()
	r := markedSpecRig(t)
	before := currentSpecification(t, r)
	createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true)))
	post := func(revision int64, want int) {
		t.Helper()
		res := r.asAlice(http.MethodPost, "/api/v1/artifacts/"+r.issue.PrimaryArtifactID+"/reviews", map[string]any{"state":"approved", "query_revision":revision})
		if res.Code != want || want == http.StatusConflict && !strings.Contains(res.Body.String(), "SNAPSHOT_MOVED") {
			t.Fatalf("review of revision %d: %d %s, want %d", revision, res.Code, res.Body, want)
		}
	}
	post(before.Revision, http.StatusConflict)
	post(currentSpecification(t, r).Revision, http.StatusCreated)
	if got := readApproval(t, r.handler, r.issue.PrimaryArtifactID).Approval.State; got != "approved" {
		t.Fatalf("fresh direct approval: %s", got)
	}
}

func TestADigestChangingWriteAppendsArtifactDigest(t *testing.T) {
	t.Parallel()
	r := markedSpecRig(t)
	proposal := createConversationNode(t, r, r.asFirst, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	check := func(want int) {
		t.Helper()
		now := currentSpecification(t, r)
		var digests []json.RawMessage
		for _, e := range issueEvents(t, r.handler, r.issue.Key) {
			if e.Type == "artifact.digest" {
				digests = append(digests, e.Payload)
			}
		}
		if len(digests) != want {
			t.Fatalf("got %d digest events, want %d", len(digests), want)
		}
		if want > 0 {
			var payload map[string]any
			if err := json.Unmarshal(digests[want-1], &payload); err != nil || payload["content_sha256"] != now.Digest || payload["artifact_id"] != r.issue.PrimaryArtifactID || payload["approval_current"] != false {
				t.Fatalf("digest event does not describe the committed head: %s", digests[want-1])
			}
		}
	}
	check(0)
	requireTaken(t, "settle the proposal", r.asAlice(http.MethodPost, statePath(r.issue.Key, proposal.Address, "settle"), nil), http.StatusOK)
	check(1)
	createConversationNode(t, r, r.asAlice, map[string]any{"op":"text", "node":proposal.Address, "text":"Retain twenty rows"})
	check(2)
	requireTaken(t, "remove the settled requirement", conversationOperation(r.issue.Key, map[string]any{"op":"delete", "node":proposal.Address}, r.asAlice), http.StatusOK)
	check(3)
}

func TestAnApprovalOnAMarkedIssueStandsByDigestNotVersion(t *testing.T) {
	t.Parallel()
	r := markedSpecRig(t)
	written := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	issue, artifact := r.issue.Key, r.issue.PrimaryArtifactID
	current := func(want string) {
		t.Helper()
		res := r.asAlice(http.MethodGet, "/api/v1/artifacts/"+artifact, nil)
		requireTaken(t, "read the latest review", res, http.StatusOK)
		approval := decodeBody[struct{ Approval model.ArtifactApproval }](t, res).Approval
		if approval.State != want || approval.DigestOwed == nil || *approval.DigestOwed || approval.CurrentSHA256 != currentSpecification(t, r).Digest {
			t.Fatalf("want %s against the current digest, got %+v", want, approval)
		}
	}
	review := func(state string) {
		t.Helper()
		before := currentSpecification(t, r)
		response := r.asAlice(http.MethodPost, "/api/v2/artifacts/"+artifact+"/reviews", map[string]any{
			"state": state, "reason": "Compare the count", "query_revision":before.Revision,
		})
		requireTaken(t, "review the specification", response, http.StatusCreated)
		stored := decodeBody[model.ArtifactReview](t, response)
		if stored.ContentSHA256 == nil || *stored.ContentSHA256 != before.Digest || stored.QueryRevision == nil || *stored.QueryRevision != before.Revision {
			t.Fatalf("document hash displaced the reviewed digest: %+v", stored)
		}
	}
	edit := func(text string) {
		t.Helper()
		createConversationNode(t, r, r.asAlice, map[string]any{"op":"text", "node":written.Address, "text":text})
	}
	review("approved")
	current("approved")
	uploadDocument(t, r.handler, "/api/v1/issues/"+issue, "spec.md", "A note about the count.\n")
	current("approved")
	edit("Retain nine rows after reload")
	current("stale")
	edit("Retain ten rows after reload")
	current("approved")
	review("changes_requested")
	current("changes_requested")
	edit("Retain nine rows after reload")
	edit("Retain ten rows after reload")
	current("changes_requested")
	review("approved")
	current("approved")
	editions := 0
	for _, event := range issueEvents(t, r.handler, issue) {
		if event.Type == "artifact.changes_requested" {
			editions++
		}
	}
	if editions != 1 {
		t.Fatalf("recorded %d requests for changes, want one", editions)
	}
}

const oldSpecAppend = `insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
	values ('requirement',$1,'text','value',$2,clock_timestamp(),'{"kind":"user","id":"alice"}',0,true)`

func TestAnUnregisteredWriterCannotChangeAMarkedRequirement(t *testing.T) {
	t.Parallel()
	r := guardedSpecRig(t)
	ctx := t.Context()
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	node := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	id := strings.TrimPrefix(node.Address, "dispatch://requirement/")
	conn, err := r.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	rows, err := conn.Query(ctx, `select pg_get_triggerdef(oid) from pg_trigger where tgrelid='graph_tuples'::regclass and not tgisinternal order by tgname`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var definition string
		if err := rows.Scan(&definition); err != nil {
			t.Fatal(err)
		}
		t.Log(definition)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, oldSpecAppend, id, "Before the mark"); err != nil {
		t.Fatal(err)
	}
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	before := takeSpecSnapshot(t, r)
	_, err = conn.Exec(ctx, oldSpecAppend, id, "After the mark")
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code != "23514" || !strings.Contains(refusal.Message, "spec-query-heads") {
		t.Errorf("an unregistered writer bypassed the committed mark: %v", err)
	}
	if after := currentSpecification(t, r); after.Digest != before.Digest || after.Revision != before.Revision || len(after.Requirements) != 1 || after.Requirements[0].Text != "Before the mark" {
		t.Fatalf("the rollback writer changed the reviewed answer: %d -> %d, %+v", before.Revision, after.Revision, after.Requirements)
	}
}

func TestTheFirstMarkFencesAnOldWriterJoiningBeforeCommit(t *testing.T) {
	t.Parallel()
	r := guardedSpecRig(t)
	ctx := t.Context()
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	node := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	hold, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx)
	var revision int64
	if err := hold.QueryRow(ctx, `select revision from spec_query_heads where issue_key=$1 for update`, r.issue.Key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	answered := make(chan int, 1)
	go func() {
		answered <- r.asAlice(http.MethodPost, "/api/v2/issues/"+r.issue.Key+"/requirements-as-nodes", map[string]any{}).Code
	}()
	testwait.UntilBeforeAnswer(t, "the mark to hold the registry and wait for the issue head", "mark", answered, func() (bool, bool) {
		var blocked bool
		err := hold.QueryRow(ctx, `select exists (select from pg_locks where locktype='advisory' and granted
			and pg_backend_pid()=any(pg_blocking_pids(pid)) and classid=1146114639 and objid=1129465159 and objsubid=1)`).Scan(&blocked)
		return blocked, err == nil && blocked
	})
	const old = `insert into server_processes (instance,commit,signing_keys,owner_lock_protocol)
		values (gen_random_uuid(),'old','{fingerprint}',$1)`
	_, err = r.database.Pool.Exec(ctx, old, store.OwnerLockProtocol)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "GX012" {
		t.Fatalf("a registration slipped between the check and the mark: %v", err)
	}
	_, err = r.database.Pool.Exec(ctx, oldSpecAppend, strings.TrimPrefix(node.Address, "dispatch://requirement/"), "During mark")
	if !errors.As(err, &refused) || refused.Code != "GX012" {
		t.Fatalf("a direct write slipped between the check and the mark: %v", err)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "first mark", answered); got != http.StatusOK {
		t.Fatalf("mark after refusing the racing writer: %d", got)
	}
	_, err = r.database.Pool.Exec(ctx, old, store.OwnerLockProtocol)
	if !errors.As(err, &refused) || refused.Code != "23514" || !strings.Contains(refused.Message, "spec-query-heads") {
		t.Fatalf("old admission after the first mark committed: %v", err)
	}
}

func TestMarkRequiresProtectionOnTheWritingConnection(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
	var fenced bool
	if err := r.database.Pool.QueryRow(t.Context(), `select exists(select from spec_query_writer_fence)`).Scan(&fenced); err != nil || fenced {
		t.Fatalf("failed mark left its fence: %v %v", err, fenced)
	}
}

func TestPrunedOldWriterCannotResumeOnItsOriginalConnection(t *testing.T) {
	t.Parallel()
	r := guardedSpecRig(t)
	ctx := t.Context()
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	node := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	id := strings.TrimPrefix(node.Address, "dispatch://requirement/")
	conn, err := r.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var instance string
	if err := conn.QueryRow(ctx, `insert into server_processes(instance,commit,owner_lock_protocol,signing_keys)
		values(gen_random_uuid(),'old',$1,'{fingerprint}') returning instance::text`, store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, oldSpecAppend, id, "From the old process"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `update server_processes set heartbeat_at=now()-interval '1 day' where instance=$1`, instance); err != nil {
		t.Fatal(err)
	}
	markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
	if pruned, err := processes.PruneExpired(ctx, r.database.Pool); err != nil || pruned != 1 {
		t.Fatalf("prune the stale registration: %d %v", pruned, err)
	}
	if _, err := conn.Exec(ctx, oldSpecAppend, id, "Still compatible until the mark"); err != nil {
		t.Fatal(err)
	}
	stale, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Rollback(ctx)
	if _, err := stale.Exec(ctx, `set transaction isolation level repeatable read`); err != nil {
		t.Fatal(err)
	}
	if _, err := stale.Exec(ctx, `select pg_current_snapshot()`); err != nil {
		t.Fatal(err)
	}
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	before := takeSpecSnapshot(t, r)
	if _, err := stale.Exec(ctx, oldSpecAppend, id, "Snapshot predating the mark"); err != nil {
		t.Fatal(err)
	}
	var refusal *pgconn.PgError
	if err := stale.Commit(ctx); !errors.As(err, &refusal) || refusal.Code != "40001" {
		t.Errorf("stale transaction survived the mark: %v", err)
	}
	for _, apply := range []func() error{
		func() error { _, err := conn.Exec(ctx, oldSpecAppend, id, "Reappeared"); return err },
		func() error { _, err := conn.Exec(ctx, `update graph_nodes set state='gone' where kind='requirement' and id=$1`, id); return err },
		func() error {
			_, err := conn.Exec(ctx, `insert into server_processes(instance,commit,owner_lock_protocol,signing_keys)
				values($1,'old',$2,'{fingerprint}')`, instance, store.OwnerLockProtocol)
			return err
		},
	} {
		if err := apply(); !errors.As(err, &refusal) || refusal.Code != "23514" || !strings.Contains(refusal.Message, "spec-query-heads") {
			t.Errorf("a pruned writer resumed: %v", err)
		}
	}
	if after := currentSpecification(t, r); after.Digest != before.Digest || after.Revision != before.Revision || len(after.Requirements) != 1 || after.Requirements[0].Text != "Still compatible until the mark" {
		t.Fatalf("pruned connection changed the marked answer: %+v", after)
	}
	other := r
	other.issue = decodeBody[settleRigIssue](t, r.asAlice(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": brokerTestProject, "title": "Still using document approval", "spec": "An unmarked issue.\n",
	}))
	if other.issue.Key == "" || other.issue.Key == r.issue.Key {
		t.Fatal("expected a separate unmarked issue")
	}
	other.spec = "dispatch://" + other.issue.Key + "/spec"
	second := createConversationNode(t, other, other.asAlice, requirementFrom(conversationSource(t, other, true))).Nodes[0]
	if _, err := conn.Exec(ctx, oldSpecAppend, strings.TrimPrefix(second.Address, "dispatch://requirement/"), "Still unmarked"); err != nil {
		t.Fatal(err)
	}
	if answer := currentSpecification(t, other); len(answer.Requirements) != 1 || answer.Requirements[0].Text != "Still unmarked" {
		t.Fatalf("unmarked issue lost the rollback append: %+v", answer)
	}
	createConversationNode(t, r, r.asAlice, map[string]any{"op": "text", "node": node.Address, "text": "Capable edit"})
	if next := currentSpecification(t, r); next.Digest == before.Digest || next.Revision <= before.Revision {
		t.Fatal("a capable writer could not advance the head")
	}
}

func TestSpecGuardInstallationRefusesBusyTables(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	ctx := t.Context()
	for _, table := range []string{"asks", "check_result_retractions", "check_results", "comments", "document_block_texts", "document_blocks", "graph_nodes", "graph_tuples", "messages", "spec_query_writer_fence"} {
		hold, err := r.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer hold.Rollback(ctx)
		if _, err := hold.Exec(ctx, `lock table `+table+` in row exclusive mode`); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = r.database.Pool.Exec(ctx, specGuardFixture)
		var conflict *pgconn.PgError
		if !errors.As(err, &conflict) || conflict.Code != "55P03" {
			t.Fatalf("installation with a writer on %s: %v", table, err)
		}
		t.Logf("busy %s refused with %s in %s", table, conflict.Code, time.Since(start))
        var residual bool
        if err:=r.database.Pool.QueryRow(ctx,`select to_regclass('public.spec_guard_display_keys') is not null or to_regclass('public.spec_query_guard_epoch') is not null`).Scan(&residual);err!=nil||residual{t.Fatal("partial installation after contention",table,err)}
        if _,err:=r.database.Pool.Exec(ctx,`begin; lock table public.asks in row exclusive mode nowait; rollback;`);err!=nil{t.Fatal("retained earlier write lock after contention",table,err)}
		if err := hold.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	seedExec(t, r.database, "install after the writer drains", specGuardFixture)
	t.Logf("idle acquisition and installation took %s", time.Since(start))
}

func guardedSpecRig(t *testing.T) settleRig {
	t.Helper()
	r := newSettleRig(t)
	seedExec(t, r.database, "protect the disposable graph store", specGuardFixture)
	return r
}

// The production migration cannot take either graph table's writer lock.
// Only the disposable database exercises this proposed installation.
const specGuardFixture = `
lock table public.asks, public.check_result_retractions, public.check_results, public.comments, public.document_block_texts, public.document_blocks, public.graph_nodes, public.graph_tuples, public.messages, public.spec_query_writer_fence in share row exclusive mode nowait;
create table public.spec_query_guard_epoch (singleton boolean primary key check (singleton));
insert into public.spec_query_guard_epoch values (true);
create function public.bump_spec_query_guard_epoch() returns trigger language plpgsql as $$
begin
    update public.spec_query_guard_epoch set singleton=true;
    return null;
end $$;
create trigger spec_guard_mark after insert on public.spec_query_writer_fence
    for each statement execute function public.bump_spec_query_guard_epoch();
alter table public.spec_query_writer_fence enable always trigger spec_guard_mark;

create function public.check_spec_head_write() returns trigger language plpgsql as $$
declare
    k text;
    node_id text;
    prior_issue text;
    issue text;
begin
    if tg_table_name='graph_tuples' then
        if tg_op='UPDATE' and (old.from_kind,old.from_id) is distinct from (new.from_kind,new.from_id) then
            raise exception using errcode='23514', message='spec-query-heads: changing a tuple owner is not supported';
        end if;
        if tg_op<>'INSERT' and old.kind='of_issue' and old.to_kind='issue' then
            prior_issue := old.to_id;
        end if;
        k := coalesce(new.from_kind,old.from_kind);
        node_id := coalesce(new.from_id,old.from_id);
    else
        if tg_op='UPDATE' and (old.kind,old.id) is distinct from (new.kind,new.id) then
            raise exception using errcode='23514', message='spec-query-heads: changing a node identity is not supported';
        end if;
        k := coalesce(new.kind,old.kind);
        node_id := coalesce(new.id,old.id);
    end if;
    for issue in select t.to_id from public.graph_tuples t
            where t.from_kind=k and t.from_id=node_id and t.kind='of_issue' and t.to_kind='issue' and t.asserted
            union select prior_issue where prior_issue is not null loop
        if exists (select from public.spec_query_heads h where h.issue_key=issue
            and h.xmin=pg_current_xact_id()::xid and not exists (
                select from public.spec_guard_display_updates u where u.issue_key=h.issue_key and u.xid=pg_current_xact_id())) then
            continue;
        end if;
        if not pg_try_advisory_xact_lock_shared(4922524893101311303) then
            raise exception using errcode='GX012', message='the server registry is changing';
        end if;
        perform singleton from public.spec_query_guard_epoch for share;
        if not found then
            raise exception using errcode='40001', message='transaction predates spec-query-heads';
        end if;
        if exists (select from public.graph_tuples m where m.from_kind='issue' and m.from_id=issue
            and m.kind='requirements_as_nodes' and m.to_kind='value' and m.to_id='true' and m.asserted) then
            raise exception using errcode='23514', message='a marked specification requires spec-query-heads';
        end if;
    end loop;
    -- A snapshot can see the mark but predate the member whose id it received.
    if not found then
        raise exception using errcode='23514', message='spec-query-heads: no owner visible for the native write';
    end if;
    return null;
end $$;
create constraint trigger spec_guard_graph_tuples_insert after insert on public.graph_tuples
    deferrable initially deferred for each row when (new.from_kind in ('requirement','check'))
    execute function public.check_spec_head_write();
alter table public.graph_tuples enable always trigger spec_guard_graph_tuples_insert;
create constraint trigger spec_guard_graph_tuples_update after update on public.graph_tuples
    deferrable initially deferred for each row when (old.from_kind in ('requirement','check') or new.from_kind in ('requirement','check'))
    execute function public.check_spec_head_write();
alter table public.graph_tuples enable always trigger spec_guard_graph_tuples_update;
create constraint trigger spec_guard_graph_tuples_delete after delete on public.graph_tuples
    deferrable initially deferred for each row when (old.from_kind in ('requirement','check'))
    execute function public.check_spec_head_write();
alter table public.graph_tuples enable always trigger spec_guard_graph_tuples_delete;
create constraint trigger spec_guard_graph_nodes_insert after insert on public.graph_nodes
    deferrable initially deferred for each row when (new.kind in ('requirement','check'))
    execute function public.check_spec_head_write();
alter table public.graph_nodes enable always trigger spec_guard_graph_nodes_insert;
create constraint trigger spec_guard_graph_nodes_update after update on public.graph_nodes
    deferrable initially deferred for each row when (old.kind in ('requirement','check') or new.kind in ('requirement','check'))
    execute function public.check_spec_head_write();
alter table public.graph_nodes enable always trigger spec_guard_graph_nodes_update;
create constraint trigger spec_guard_graph_nodes_delete after delete on public.graph_nodes
    deferrable initially deferred for each row when (old.kind in ('requirement','check'))
    execute function public.check_spec_head_write();
alter table public.graph_nodes enable always trigger spec_guard_graph_nodes_delete;
create table public.spec_guard_display_keys (
    xid xid8 not null,
    kind text not null,
    id text not null,
    primary key(xid,kind,id)
);
create table public.spec_guard_display_updates (issue_key text primary key, xid xid8 not null);
create function public.spec_guard_changed_display() returns trigger language plpgsql as $$
declare
    prior jsonb;
    next_row jsonb;
    item jsonb;
    source_kind text;
    source_id text;
begin
    if tg_op <> 'INSERT' then prior:=to_jsonb(old); end if;
    if tg_op <> 'DELETE' then next_row:=to_jsonb(new); end if;
    if prior = next_row then return null; end if;
    for item in select distinct q from unnest(array[prior,next_row]) q where q is not null loop
        source_kind := tg_argv[0];
        source_id := item->>'id';
        case tg_table_name
        when 'graph_nodes' then source_kind:=item->>'kind';
        when 'graph_tuples' then
            source_kind:=item->>'from_kind';source_id:=item->>'from_id';
            if item->>'kind'='shaped' and item->>'to_kind'='requirement' then
                insert into public.spec_guard_display_keys values(pg_current_xact_id(),'member',item->>'to_id') on conflict do nothing;
            end if;
        when 'document_blocks' then source_id:=item->>'node_id';
        when 'document_block_texts' then
            select node_id into source_id from public.document_blocks where artifact_id=(item->>'artifact_id')::uuid and block_id=item->>'block_id';
        when 'check_results' then
            if item->>'check_artifact_id' is not null then continue; end if;
            source_id:=item->>'check_issue_key';
        when 'check_result_retractions' then
            select check_issue_key into source_id from public.check_results where id=(item->>'result_id')::uuid and check_artifact_id is null;
        else null;
        end case;
        if source_id is not null then
            insert into public.spec_guard_display_keys values(pg_current_xact_id(),source_kind,source_id) on conflict do nothing;
        end if;
    end loop;
    return null;
end $$;
create function public.spec_guard_refresh_display() returns trigger language plpgsql as $$
begin
    if not exists(select from public.spec_guard_display_keys where xid=new.xid) then return null; end if;
    perform singleton from public.spec_query_guard_epoch for share;
    if not found then raise exception using errcode='40001', message='display transaction predates guard';end if;
    with changed as (
        delete from public.spec_guard_display_keys where xid=new.xid returning kind,id
    ), member as (
        select t.from_kind as kind,t.from_id as id from changed c
        cross join lateral (
            select distinct on (g.from_kind,g.from_id,g.kind) g.from_kind,g.from_id,g.kind,g.asserted
            from public.graph_tuples g where g.to_kind=c.kind and g.to_id=c.id and g.kind in ('part_of','serves')
              and g.from_kind in ('requirement','check') order by g.from_kind,g.from_id,g.kind,g.seq desc
        ) t where t.asserted
        union select 'requirement',id from changed where kind='member'
        union select 'requirement',t.to_id from changed c cross join lateral (
            select distinct on (g.to_id) g.to_id,g.asserted from public.graph_tuples g
            where g.from_kind=c.kind and g.from_id=c.id and g.kind='shaped' and g.to_kind='requirement'
            order by g.to_id,g.seq desc
        ) t where t.asserted
    ), affected as (
        select id issue_key from changed where kind='result'
        union select t.to_id from member m cross join lateral (
            select distinct on (g.to_id) g.to_id,g.asserted from public.graph_tuples g
            where g.from_kind=m.kind and g.from_id=m.id and g.kind='of_issue' and g.to_kind='issue'
            order by g.to_id,g.seq desc
        ) t where t.asserted
        union select s.issue_key from changed c join public.spec_query_requirement_sources s on s.requirement_id=c.id where c.kind='requirement'
    ), held as materialized (
        select h.issue_key from public.spec_query_heads h join affected a using(issue_key)
        where h.xmin is distinct from pg_current_xact_id()::xid order by h.issue_key collate "C" for update of h
    ), moved as (
        update public.spec_query_heads h set revision=h.revision+1 from held l where h.issue_key=l.issue_key returning h.issue_key
    ) insert into public.spec_guard_display_updates select issue_key,pg_current_xact_id() from moved
        on conflict(issue_key) do update set xid=excluded.xid;
    return null;
end $$;
create constraint trigger spec_guard_refresh after insert on public.spec_guard_display_keys
    deferrable initially deferred for each row execute function public.spec_guard_refresh_display();
alter table public.spec_guard_display_keys enable always trigger spec_guard_refresh;
create trigger spec_display_asks after update or delete on public.asks for each row  execute function public.spec_guard_changed_display('ask');
alter table public.asks enable always trigger spec_display_asks;
create trigger spec_display_check_result_retractions after insert or update or delete on public.check_result_retractions for each row  execute function public.spec_guard_changed_display('result');
alter table public.check_result_retractions enable always trigger spec_display_check_result_retractions;
create trigger spec_display_check_results after insert or update or delete on public.check_results for each row  execute function public.spec_guard_changed_display('result');
alter table public.check_results enable always trigger spec_display_check_results;
create trigger spec_display_comments after update or delete on public.comments for each row  execute function public.spec_guard_changed_display('comment');
alter table public.comments enable always trigger spec_display_comments;
create trigger spec_display_document_block_texts after insert or update or delete on public.document_block_texts for each row  execute function public.spec_guard_changed_display('block');
alter table public.document_block_texts enable always trigger spec_display_document_block_texts;
create trigger spec_display_document_blocks after update or delete on public.document_blocks for each row  execute function public.spec_guard_changed_display('block');
alter table public.document_blocks enable always trigger spec_display_document_blocks;
create trigger spec_display_graph_nodes after update or delete on public.graph_nodes for each row when (old.kind in ('requirement','check','block','ask','comment','message')) execute function public.spec_guard_changed_display('node');
alter table public.graph_nodes enable always trigger spec_display_graph_nodes;
create trigger spec_display_graph_tuples after update or delete on public.graph_tuples for each row when (old.from_kind in ('requirement','check','block','ask')) execute function public.spec_guard_changed_display('tuple');
alter table public.graph_tuples enable always trigger spec_display_graph_tuples;
create trigger spec_display_messages after update or delete on public.messages for each row  execute function public.spec_guard_changed_display('message');
alter table public.messages enable always trigger spec_display_messages;

`

func TestPartialGuardCannotAuthorizeTheMark(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	partial := strings.Replace(specGuardFixture, "alter table public.graph_tuples enable always trigger spec_guard_graph_tuples_insert;", "", 1)
	if partial == specGuardFixture {
		t.Fatal("failed to remove one part of the installation")
	}
	seedExec(t, r.database, "incomplete installation", partial)
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
}

func TestGuardRetainsRollbackAndMeasuresWriterCost(t *testing.T) {
	r := newSettleRig(t)
	ctx := t.Context()
	node := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	id := strings.TrimPrefix(node.Address, "dispatch://requirement/")
	conn, err := r.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	measure := func(label string) {
		t.Helper()
		samples := make([]int64, 0, 50)
		for i := range 55 {
			start := time.Now()
			if _, err := conn.Exec(ctx, oldSpecAppend, id, "Pre-mark compatibility"); err != nil {
				t.Fatal(err)
			}
			if i >= 5 {
				samples = append(samples, time.Since(start).Nanoseconds())
			}
		}
		sorted := slices.Sorted(slices.Values(samples))
		t.Logf("legacy append %s backend=%d p90_ns=%d samples_ns=%v", label, conn.Conn().PgConn().PID(), sorted[44], samples)
	}
	measure("baseline")
	seedExec(t, r.database, "protect the same connection", specGuardFixture)
	measure("protected")
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	aborted, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer aborted.Rollback(ctx)
	if ready, err := processes.SpecQueryHeadsReady(ctx, aborted); err != nil || !ready {
		t.Fatalf("could not reserve the first mark: %t %v", ready, err)
	}
	if err := aborted.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var fenced bool
	if err := conn.QueryRow(ctx, `select exists(select from spec_query_writer_fence)`).Scan(&fenced); err != nil || fenced {
		t.Fatalf("rolled back registration gate persisted: %t %v", fenced, err)
	}
	if _, err := conn.Exec(ctx, oldSpecAppend, id, "After the rollback"); err != nil {
		t.Fatal(err)
	}
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	before := takeSpecSnapshot(t, r)
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{FromKind: "requirement", FromID: id, Kind: "text",
		ToKind: "value", ToID: "Uncommitted", At: time.Now(), Who: model.BrowserActor("alice"), Asserted: true}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if after := currentSpecification(t, r); after.Digest != before.Digest || after.Revision != before.Revision || len(after.Requirements) != 1 || after.Requirements[0].Text != "After the rollback" {
		t.Fatalf("rolled back write changed answer: %+v", after)
	}
	for _, e := range issueEvents(t, r.handler, r.issue.Key) {
		if e.Type == "artifact.digest" {
			t.Fatal("rolled back edit published a digest")
		}
	}
}

func TestOldSnapshotCannotAppendToANodeCreatedAfterThatSnapshot(t *testing.T) {
	t.Parallel()
	r := markedSpecRig(t)
	ctx := t.Context()
	conn, err := r.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	old, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	if _, err := old.Exec(ctx, `set transaction isolation level repeatable read`); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := old.QueryRow(ctx, `select count(*) from graph_tuples where from_kind='issue' and from_id=$1
		and kind='requirements_as_nodes' and asserted`, r.issue.Key).Scan(&count); err != nil || count != 1 {
		t.Fatalf("the old snapshot must include the mark: %d %v", count, err)
	}
	node := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	id := strings.TrimPrefix(node.Address, "dispatch://requirement/")
	before := takeSpecSnapshot(t, r)
	if err := old.QueryRow(ctx, `select count(*) from graph_tuples where from_kind='requirement' and from_id=$1
		and kind='of_issue'`, id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("the old snapshot must predate the new requirement: %d %v", count, err)
	}
	if _, err := old.Exec(ctx, oldSpecAppend, id, "Owner invisible to this transaction"); err != nil {
		t.Fatal(err)
	}
	var refused *pgconn.PgError
	if err := old.Commit(ctx); !errors.As(err, &refused) || refused.Code != "23514" || !strings.Contains(refused.Message, "spec-query-heads") {
		t.Errorf("writer bypassed the mark through an invisible owner: %v", err)
	}
	if after := currentSpecification(t, r); after.Digest != before.Digest || after.Revision != before.Revision || len(after.Requirements) != 1 || after.Requirements[0].Text != "Retain ten rows after reload" {
		t.Fatalf("invisible owner let the reviewed answer move: %d -> %d, %+v", before.Revision, after.Revision, after.Requirements)
	}
}

func TestDisplayChangeDoesNotLicenseNativeAppend(t *testing.T) {
 r:=guardedSpecRig(t);writeAuthoredCheck(t,r.handler,r.issue.Key,nil);announceSpecWriter(t,r,"new");addSpecWriter(t,r,"new",true);markAs(t,r,r.asAlice,200,`"requirements_as_nodes":true`)
 original:=currentSpecification(t,r);req:=original.Requirements[0];tx,err:=r.database.Pool.Begin(t.Context());if err!=nil{t.Fatal(err)};defer tx.Rollback(t.Context())
 if _,err:=tx.Exec(t.Context(),`update comments set body='not a license' where id=$1`,req.Parent.ID);err!=nil{t.Fatal(err)}
 if _,err:=tx.Exec(t.Context(),`set constraints spec_guard_refresh immediate`);err!=nil{t.Fatal(err)}
 var raised bool;if err:=tx.QueryRow(t.Context(),`select exists(select from spec_guard_display_updates where issue_key=$1 and xid=pg_current_xact_id())`,r.issue.Key).Scan(&raised);err!=nil||!raised{t.Fatal("unobserved display change",err)}
 if _,err:=tx.Exec(t.Context(),oldSpecAppend,req.ID,"leak via observer");err!=nil{t.Fatal(err)}
 var refusal *pgconn.PgError
 if err:=tx.Commit(t.Context());!errors.As(err,&refusal)||refusal.Code!="23514"{t.Fatalf("display change authorized a raw native append: %v",err)}
 if after:=currentSpecification(t,r);after.Revision!=original.Revision||after.Digest!=original.Digest||after.Requirements[0].Parent.Text!=req.Parent.Text{t.Fatal("authorization failure did not roll back both edits")}
}
