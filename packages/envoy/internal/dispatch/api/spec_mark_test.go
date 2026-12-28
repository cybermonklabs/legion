package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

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
	r := newSettleRig(t)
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
	r := newSettleRig(t)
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
	r := newSettleRig(t)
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
		r := newSettleRig(t)
		if historical {
			announceSpecWriter(t, r, "old")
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
		t.Logf("old historical row=%t, announcements=%d, announcements alone permit=%t, correct decision=%t", historical, rows, allNew, historical)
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

func TestMarkRefusesAnIncompleteOrStaleFleet(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"missing census", "no agreement", "missing capability", "stale census", "stale peer", "unstamped", "mixed capable", "outdated agreement"} {
		t.Run(kind, func(t *testing.T) {
			r := newSettleRig(t)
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
	r := newSettleRig(t)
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
	r := newSettleRig(t)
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

func TestAnUnregisteredWriterCannotChangeAMarkedRequirement(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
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
	const legacy = `insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		values ('requirement',$1,'text','value',$2,clock_timestamp(),'{"kind":"user","id":"alice"}',0,true)`
	if _, err := conn.Exec(ctx, legacy, id, "Before the mark"); err != nil {
		t.Fatal(err)
	}
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	before := takeSpecSnapshot(t, r)
	_, err = conn.Exec(ctx, legacy, id, "After the mark")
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
	r := newSettleRig(t)
	ctx := t.Context()
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true)))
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
