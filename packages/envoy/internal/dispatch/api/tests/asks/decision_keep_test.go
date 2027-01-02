//go:build testhooks

package asks_test

import (
	"cmp"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/agreements"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type keptRow struct {
	sum, keptBy, writtenBy string
	changedVersion         int
	keptAt                 time.Time
}

func (row keptRow) same(other keptRow) bool {
	return row.sum == other.sum && row.keptBy == other.keptBy && row.writtenBy == other.writtenBy &&
		row.changedVersion == other.changedVersion && row.keptAt.Equal(other.keptAt)
}

func TestAKeepIsTwoAppendsOnTheDecisionNodeThatDecisionKeepsProjects(t *testing.T) {
	t.Parallel()
	handler, database, _, s := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	apitest.RequireAgentWrite(t, "the agent's decisions", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "choices.md", "content": apitest.KeptDocument, "actor": apitest.SessionActor(),
	}), http.StatusCreated)
	choices := apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md")
	read := func(block string) displaymodel.Decision {
		t.Helper()
		document, err := api.ServerLoadArtifactForTest(s, ctx, database.Pool, choices.Id)
		if err != nil {
			t.Fatalf("load choices.md: %v", err)
		}
		decision, found, err := api.ServerReadDecisionNodeForTest(s, ctx, database.Pool, model.Actor{Kind: "user", ID: "alice"}, document, block)
		if err != nil || !found {
			t.Fatalf("read the decision %s: found %t, %v", block, found, err)
		}
		return decision
	}
	keep := func(login, sum string) model.DecisionKeep {
		t.Helper()
		kept := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+choices.Id+"/blocks/d1/keep", map[string]any{"text_sha256": sum}, login)
		if kept.Code != http.StatusOK {
			t.Fatalf("%s keeps d1: status=%d body=%s", login, kept.Code, kept.Body.String())
		}
		return apitest.DecodeBody[model.DecisionKeep](t, kept)
	}
	row := func() keptRow {
		t.Helper()
		var held keptRow
		if err := database.Pool.QueryRow(ctx, `
			select text_sha256, login, xmin::text, changed_version, agreed_at
			from agreements where artifact_id = $1::uuid and block_id = 'd1' order by agreed_at desc, id desc limit 1
		`, choices.Id).Scan(&held.sum, &held.keptBy, &held.writtenBy, &held.changedVersion, &held.keptAt); err != nil {
			t.Fatalf("read the newest agreement with d1: %v", err)
		}
		return held
	}
	keptEvents := func() []int64 {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select id from events where type = 'decision.kept' and payload->>'artifact_id' = $1 order by id
		`, choices.Id)
		if err != nil {
			t.Fatalf("read the decision.kept events: %v", err)
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("scan a decision.kept event: %v", err)
			}
			ids = append(ids, id)
		}
		return ids
	}

	before := read("d1")
	if want := ":::decision{#d1 replaced=\"false\"}\n" + apitest.KeptWords + "\n:::\n"; before.Text != want || before.TextSHA256 != decisionread.TextSum(want) {
		t.Fatalf("d1 reads the words %q summed %s, want its own words %q and their sum %s, without the reading",
			before.Text, before.TextSHA256, want, decisionread.TextSum(want))
	}
	if !before.WaitingReview || before.Kept != nil || before.Replaced {
		t.Fatalf("the agent's d1 before any Keep = %+v, want it waiting for review, kept by nobody", before)
	}

	served := keep("alice", before.TextSHA256)
	events := keptEvents()
	if len(events) != 1 {
		t.Fatalf("the Keep appended %d decision.kept events, want one", len(events))
	}
	var changed int
	if err := database.Pool.QueryRow(ctx, `select changed_version from document_blocks where artifact_id = $1::uuid and block_id = 'd1'`, choices.Id).Scan(&changed); err != nil {
		t.Fatalf("read d1's changed version: %v", err)
	}
	kept := row()
	if kept.sum != before.TextSHA256 || kept.keptBy != "alice" || kept.changedVersion != changed {
		t.Fatalf("the newest agreement with d1 = %+v, want sum %s, alice, at the version %d that last changed d1's text",
			kept, before.TextSHA256, changed)
	}
	if served.BlockID != "d1" || served.KeptBy != "alice" || served.ChangedVersion != changed || !served.KeptAt.Equal(kept.keptAt) {
		t.Fatalf("the Keep answered %+v, want the agreement %+v", served, kept)
	}
	after := read("d1")
	if after.WaitingReview || after.Kept == nil || after.Kept.KeptBy != "alice" || after.Kept.TextSHA256 != before.TextSHA256 {
		t.Fatalf("d1 after alice's Keep = %+v (kept %+v), want kept by alice and waiting for no review", after, after.Kept)
	}
	rig := agreementRig{database: database, document: choices.Id, block: "d1"}
	rig.requireOldPlaces(t, "after alice's Keep", "alice", before.TextSHA256)

	edit := func(find, with string) {
		t.Helper()
		next := apitest.LatestVersion(t, database, choices.Id).Number + 1
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+choices.Id+"/edits", map[string]any{
			"actor": apitest.SessionActor(), "ops": []map[string]string{apitest.ReplaceOp(find, with)},
		})
		testserver.AdviceFromResponse(t, response.Code, response.Body.String())
		if answer := apitest.DecodeBody[documents.EditArtifactResponseForTest](t, response); answer.Applied != 1 || !answer.Changed {
			t.Fatalf("the edit of %q answered %+v, want one op applied and the document changed", find, answer)
		}
		apitest.WaitForArtifactVersion(t, handler, choices.Id, next)
	}
	edit("for every service.", "for every public service.")
	if edited := read("d1"); edited.TextSHA256 != before.TextSHA256 || edited.WaitingReview {
		t.Fatalf("d1 after its reading's edit = %+v, want its sum %s and no review waiting", edited, before.TextSHA256)
	}

	var moved int
	if err := database.Pool.QueryRow(ctx, `select changed_version from document_blocks where artifact_id = $1::uuid and block_id = 'd1'`, choices.Id).Scan(&moved); err != nil {
		t.Fatalf("read d1's row after its reading's edit: %v", err)
	}
	if moved == changed {
		t.Fatalf("the reading's edit left d1's row at version %d; this case needs it moved", changed)
	}
	keep("alice", before.TextSHA256)
	if again := row(); again.changedVersion != changed {
		t.Fatalf("the Keep after the reading's edit recorded the version %d on the row, want %d, the version d1's words last changed in, not %d, which moved only its reading",
			again.changedVersion, changed, moved)
	}
	var payload string
	var whole bool
	if err := database.Pool.QueryRow(ctx, `
		select payload::text, payload = jsonb_build_object('artifact_id', $1::text, 'block_id', 'd1', 'changed_version', $2::int) from events
		where type = 'decision.kept' and payload->>'artifact_id' = $1 order by id desc limit 1
	`, choices.Id, changed).Scan(&payload, &whole); err != nil || !whole {
		t.Fatalf("the Keep after the reading's edit recorded the decision.kept %s (%v), want d1 of %s at the version %d alone", payload, err, choices.Id, changed)
	}
	kept = row()

	edit(apitest.KeptWords, "We ship gRPC first.")
	reworded := read("d1")
	if !reworded.WaitingReview || reworded.TextSHA256 == before.TextSHA256 {
		t.Fatalf("d1 after its words changed = %+v, want a new sum and waiting for review again", reworded)
	}
	keptEventsHeld := len(keptEvents())
	stale := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+choices.Id+"/blocks/d1/keep", map[string]any{"text_sha256": before.TextSHA256}, "alice")
	if stale.Code != http.StatusConflict || apitest.DecodeBody[apitest.RefusalAnswer](t, stale).Code != "DECISION_CHANGED" {
		t.Fatalf("a Keep of the sum d1 had before its words changed: status=%d body=%s, want 409 DECISION_CHANGED", stale.Code, stale.Body.String())
	}
	if len(keptEvents()) != keptEventsHeld || !row().same(kept) {
		t.Fatalf("the refused Keep wrote something: %d decision.kept events, row %+v (was %+v)",
			len(keptEvents()), row(), kept)
	}

	bearer := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+choices.Id+"/blocks/d1/keep", map[string]any{"text_sha256": reworded.TextSHA256})
	if bearer.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, bearer).Code != apicode.OAuthScopeRequired.V1Name() {
		t.Fatalf("a session's Keep: status=%d body=%s, want 403 %s", bearer.Code, bearer.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}

	keep("bob", reworded.TextSHA256)
	if again := read("d1"); again.WaitingReview || again.Kept == nil || again.Kept.KeptBy != "bob" || row().keptBy != "bob" {
		t.Fatalf("d1 after bob's Keep = %+v (kept %+v, row %+v), want kept by bob and waiting for no review", again, again.Kept, row())
	}
	rig.requireOldPlaces(t, "after bob's Keep", "bob", reworded.TextSHA256)

	replaced := read("d2")
	if !replaced.Replaced || replaced.WaitingReview || replaced.Kept != nil {
		t.Fatalf("the replaced d2 = %+v, want replaced and waiting for no review", replaced)
	}
	retired := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+choices.Id+"/blocks/d2/keep", map[string]any{"text_sha256": replaced.TextSHA256}, "alice")
	if retired.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusalAnswer](t, retired).Code != "TARGET_NOT_FOUND" {
		t.Fatalf("a Keep of the replaced d2: status=%d body=%s, want 404 TARGET_NOT_FOUND", retired.Code, retired.Body.String())
	}
}

type agreementRig struct {
	handler                http.Handler
	database               *store.Store
	issue, document, block string
	onState                bool
}

type agreeing struct{ login, token, session string }

type agreementRecord struct {
	login, maker, sum string
	at                time.Time
}

func (record agreementRecord) String() string {
	return record.login + " through " + cmp.Or(record.maker, "nobody") + " with " + record.sum
}

func (rig agreementRig) send(t *testing.T, by agreeing) *httptest.ResponseRecorder {
	t.Helper()
	method, path, body := http.MethodPost, "/api/v1/artifacts/"+rig.document+"/blocks/"+rig.block+"/keep", map[string]any{"text_sha256": rig.decision(t).TextSHA256}
	if rig.onState {
		method, path = http.MethodPut, "/api/v2/issues/"+rig.issue+"/decisions/"+rig.block+"/state"
		body["state"] = "kept"
	}
	if by.token == "" {
		return apitest.DispatchRequest(t, rig.handler, method, path, body, by.login)
	}
	return apitest.AgentRequest(t, rig.handler, method, path+"?session="+by.session, body, by.token)
}

func (rig agreementRig) agree(t *testing.T, by agreeing) model.DecisionKeep {
	t.Helper()
	answer := rig.send(t, by)
	if answer.Code != http.StatusOK {
		t.Fatalf("%s (session %q) agrees with %s: status=%d body=%s", by.login, by.session, rig.block, answer.Code, answer.Body.String())
	}
	keep := apitest.DecodeBody[model.DecisionKeep](t, answer)
	if keep.ArtifactID != rig.document || keep.BlockID != rig.block || keep.KeptBy != by.login {
		t.Fatalf("%s's agreement with %s answers %+v, want that agreement", by.login, rig.block, keep)
	}
	return keep
}

func (rig agreementRig) takeBack(t *testing.T, by agreeing) {
	t.Helper()
	maker := agreements.Maker{}
	if by.session != "" {
		maker.Session = &by.session
	}
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		_, _, err := agreements.TakeBack(t.Context(), tx, by.login, agreements.Decision{ArtifactID: rig.document, BlockID: rig.block, TextSHA256: rig.decision(t).TextSHA256}, maker)
		return err
	}); err != nil {
		t.Fatalf("%s (session %q) takes their agreement back: %v", by.login, by.session, err)
	}
}

func (rig agreementRig) stored(t *testing.T) []agreementRecord {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `select login, coalesce(session, token_id, ''), text_sha256, agreed_at from agreements
		where artifact_id = $1::uuid and block_id = $2 order by agreed_at, id`, rig.document, rig.block)
	if err != nil {
		t.Fatal(err)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record agreementRecord, err error) {
		err = row.Scan(&record.login, &record.maker, &record.sum, &record.at)
		return record, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func (rig agreementRig) requireStored(t *testing.T, when string, want ...agreementRecord) []agreementRecord {
	t.Helper()
	held := rig.stored(t)
	same := len(held) == len(want)
	for index := 0; same && index < len(want); index++ {
		same = held[index].String() == want[index].String() && (want[index].at.IsZero() || held[index].at.Equal(want[index].at))
	}
	if !same {
		t.Fatalf("%s %s has the agreements %v, want %v", when, rig.block, held, want)
	}
	return held
}

func (rig agreementRig) keptEvents(t *testing.T) int {
	t.Helper()
	var events int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'decision.kept' and payload->>'artifact_id' = $1`, rig.document).Scan(&events); err != nil {
		t.Fatal(err)
	}
	return events
}

func (rig agreementRig) requireKept(t *testing.T, when, login string, waiting bool) {
	t.Helper()
	decision := rig.decision(t)
	kept := ""
	if decision.Kept != nil {
		kept = decision.Kept.KeptBy
	}
	if kept != login || decision.WaitingReview != waiting {
		t.Fatalf("%s %s is kept by %q and waits for review: %t; want %q and %t", when, rig.block, kept, decision.WaitingReview, login, waiting)
	}
}

func (rig agreementRig) decision(t *testing.T) displaymodel.Decision {
	t.Helper()
	for _, decision := range testserver.ReadIssueDecisions(t, rig.handler, rig.issue).Decisions {
		if decision.BlockID == rig.block {
			return decision
		}
	}
	t.Fatalf("the decisions of %s hold no %s", rig.issue, rig.block)
	return displaymodel.Decision{}
}

func (rig agreementRig) requireOldPlaces(t *testing.T, when, login, sum string) {
	t.Helper()
	var row, link, value string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		with address as (select ref_key || '#' || $2 as id from artifacts where id = $1::uuid)
		select coalesce((select kept_by || ' ' || text_sha256 from decision_keeps where artifact_id = $1::uuid and block_id = $2), ''),
		       coalesce((select string_agg(named.to_id, ' ' order by named.to_id) from (
		         select distinct on (t.to_id) t.to_id, t.asserted from graph_tuples t, address where t.from_id = address.id and t.kind = 'kept_by' order by t.to_id, t.seq desc
		       ) named where named.asserted), ''),
		       coalesce((select case when t.asserted then t.to_id end from graph_tuples t, address where t.from_id = address.id and t.kind = 'kept_text_sum' order by t.seq desc limit 1), '')
	`, rig.document, rig.block).Scan(&row, &link, &value); err != nil {
		t.Fatal(err)
	}
	if wantRow := strings.TrimSpace(login + " " + sum); row != wantRow || link != login || value != sum {
		t.Fatalf("%s an older build reads of %s the row %q, the link %q and the value %q; want %q, %q and %q", when, rig.block, row, link, value, wantRow, login, sum)
	}
}

func onEachKeepRoute(t *testing.T, run func(*testing.T, agreementRig)) {
	t.Helper()
	for name, onState := range map[string]bool{"POST keep": false, "PUT state": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			apitest.CreateReferenceAPIProject(t, handler, "CORE")
			issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
			apitest.RequireAgentWrite(t, "the agent's decisions", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "choices.md", "content": apitest.KeptDocument, "actor": apitest.SessionActor(),
			}), http.StatusCreated)
			rig := agreementRig{
				handler: handler, database: database, issue: issue.Key,
				document: apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md").Id, block: "d1", onState: onState,
			}
			run(t, rig)
		})
	}
}

func (rig agreementRig) reword(t *testing.T, from, to string) {
	t.Helper()
	next := apitest.LatestVersion(t, rig.database, rig.document).Number + 1
	response := apitest.SessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.document+"/edits", map[string]any{
		"actor": apitest.SessionActor(), "ops": []map[string]string{apitest.ReplaceOp(from, to)},
	})
	testserver.AdviceFromResponse(t, response.Code, response.Body.String())
	apitest.WaitForArtifactVersion(t, rig.handler, rig.document, next)
}

func (rig agreementRig) agentOf(t *testing.T, login, name string) agreeing {
	t.Helper()
	token := apitest.MintPersonalToken(t, rig.handler, login, name, []string{model.ScopePerson, model.ScopeApprove})
	return agreeing{login: login, token: token.Token, session: "session-" + name}
}

func TestASecondPersonsAgreementLeavesTheFirst(t *testing.T) {
	t.Parallel()
	onEachKeepRoute(t, func(t *testing.T, rig agreementRig) {
		alice, bob, sum := agreeing{login: "alice"}, agreeing{login: "bob"}, rig.decision(t).TextSHA256
		ofAlice, ofBob := agreementRecord{login: "alice", sum: sum}, agreementRecord{login: "bob", sum: sum}
		rig.agree(t, alice)
		rig.requireOldPlaces(t, "after alice agreed", "alice", sum)
		rig.agree(t, bob)
		rig.requireStored(t, "after both agreed", ofAlice, ofBob)
		rig.requireKept(t, "after both agreed", "bob", false)
		rig.requireOldPlaces(t, "after both agreed", "bob", sum)
		rig.takeBack(t, bob)
		rig.requireStored(t, "after bob took his back", ofAlice)
		rig.requireKept(t, "after bob took his back", "alice", false)
		rig.requireOldPlaces(t, "after bob took his back", "alice", sum)
		rig.takeBack(t, alice)
		rig.requireStored(t, "after both took theirs back")
		rig.requireKept(t, "after both took theirs back", "", true)
		rig.requireOldPlaces(t, "after both took theirs back", "", "")
	})
}

func TestKeptNamesTheNewestAgreementWithThePresentWords(t *testing.T) {
	t.Parallel()
	onEachKeepRoute(t, func(t *testing.T, rig agreementRig) {
		const otherWords = "We ship gRPC first."
		alice, first := agreeing{login: "alice"}, rig.decision(t).TextSHA256
		rig.agree(t, alice)
		rig.reword(t, apitest.KeptWords, otherWords)
		rig.requireKept(t, "after the text changed", "alice", true)
		second := rig.decision(t).TextSHA256
		rig.agree(t, alice)
		held := rig.requireStored(t, "after alice agreed with both texts", agreementRecord{login: "alice", sum: first}, agreementRecord{login: "alice", sum: second})
		rig.requireKept(t, "after alice agreed with both texts", "alice", false)
		rig.requireOldPlaces(t, "after alice agreed with both texts", "alice", second)
		rig.reword(t, otherWords, apitest.KeptWords)
		if sum := rig.decision(t).TextSHA256; sum != first {
			t.Fatalf("the first words are back with the sum %s, want %s", sum, first)
		}
		rig.requireKept(t, "after the first text came back", "alice", false)
		events := rig.keptEvents(t)
		rig.agree(t, alice)
		rig.requireStored(t, "after alice agreed with the first text again", held...)
		if appended := rig.keptEvents(t) - events; rig.onState && appended != 0 {
			t.Errorf("an agreement that stands appends %d decision.kept events, want none", appended)
		}
		rig.requireKept(t, "after alice agreed with the first text again", "alice", false)
		rig.requireOldPlaces(t, "after alice agreed with the first text again", "alice", first)
		rig.takeBack(t, alice)
		rig.requireStored(t, "after alice took hers back")
		rig.requireKept(t, "after alice took hers back", "", true)
		rig.requireOldPlaces(t, "after alice took hers back", "", "")
	})
}

func TestAnAgreementThatStandsAppendsAnEventOnOneRoute(t *testing.T) {
	t.Parallel()
	onEachKeepRoute(t, func(t *testing.T, rig agreementRig) {
		lastSeq := func() int {
			t.Helper()
			var seq int
			if err := rig.database.Pool.QueryRow(t.Context(), `select max(seq) from events where issue_key = $1`, rig.issue).Scan(&seq); err != nil {
				t.Fatal(err)
			}
			return seq
		}
		alice := agreeing{login: "alice"}
		first := rig.send(t, alice)
		held, seq := rig.requireStored(t, "after alice agreed", agreementRecord{login: "alice", sum: rig.decision(t).TextSHA256}), lastSeq()
		again := rig.send(t, alice)
		if first.Code != http.StatusOK || again.Code != http.StatusOK ||
			apitest.DecodeBody[model.DecisionKeep](t, again) != apitest.DecodeBody[model.DecisionKeep](t, first) {
			t.Fatalf("alice agrees twice and gets %d %s, then %d %s; want the same agreement", first.Code, first.Body.String(), again.Code, again.Body.String())
		}
		rig.requireStored(t, "after alice agreed again", held...)
		wantEvents, wantSeq := 2, seq+1
		if rig.onState {
			wantEvents, wantSeq = 1, seq
		}
		if events, now := rig.keptEvents(t), lastSeq(); events != wantEvents || now != wantSeq {
			t.Errorf("after both there are %d decision.kept events and the issue stands at %d, want %d and %d", events, now, wantEvents, wantSeq)
		}
	})
}

func TestAnAgentsAgreementLeavesThePersonsOwn(t *testing.T) {
	t.Parallel()
	onEachKeepRoute(t, func(t *testing.T, rig agreementRig) {
		sum := rig.decision(t).TextSHA256
		alice, bob := agreeing{login: "alice"}, agreeing{login: "bob"}
		helper, second, ofBob := rig.agentOf(t, "alice", "helper"), rig.agentOf(t, "alice", "second"), rig.agentOf(t, "bob", "of-bob")

		rig.agree(t, alice)
		own := rig.requireStored(t, "after alice agreed", agreementRecord{login: "alice", sum: sum})
		rig.agree(t, helper)
		rig.requireStored(t, "after alice's agent agreed too", own...)
		rig.takeBack(t, helper)
		rig.requireStored(t, "after alice's agent took it back", own...)
		rig.takeBack(t, alice)

		rig.agree(t, helper)
		through := rig.requireStored(t, "after the agent alone agreed", agreementRecord{login: "alice", maker: helper.session, sum: sum})[0]
		rig.agree(t, second)
		through.maker = second.session
		rig.requireStored(t, "after a second agent agreed", through)
		rig.agree(t, alice)
		if now := rig.requireStored(t, "after alice herself agreed", agreementRecord{login: "alice", sum: sum}); !now[0].at.After(through.at) {
			t.Errorf("alice's own agreement keeps the time %s of her agent's", now[0].at)
		}
		rig.takeBack(t, alice)
		rig.agree(t, helper)
		rig.takeBack(t, helper)
		rig.requireStored(t, "after the agent took back what it made")

		rig.agree(t, alice)
		held := rig.stored(t)
		rig.agree(t, ofBob)
		rig.requireStored(t, "after bob's agent agreed", held[0], agreementRecord{login: "bob", maker: ofBob.session, sum: sum})
		rig.takeBack(t, ofBob)
		rig.requireStored(t, "after bob's agent took it back", held...)
		rig.agree(t, bob)
		rig.agree(t, ofBob)
		rig.takeBack(t, ofBob)
		rig.requireStored(t, "after bob agreed and his agent tried to take it back", held[0], agreementRecord{login: "bob", sum: sum})
	})
}

const holdAgentVersionEvents = `
	create function hold_agent_version_event() returns trigger language plpgsql as $$
	begin
		perform pg_advisory_xact_lock(tg_argv[0]::bigint);
		return new;
	end $$;
	create trigger hold_agent_version_event before insert on events for each row
		when (new.type in ('artifact.version', 'artifact.removed') and new.actor->>'id' = '` + apitest.DecidingSession + `')
		execute function hold_agent_version_event('1150019');`

// A Keep reads the decision on the pool, holding no lock, compares the posted sum with it, and only
// then takes the issue's owner lock, which an agent's write of the decision's document takes too.
// A write that commits while the Keep waits for that lock changes what the Keep would record, so
// the Keep reads the decision again under it: an edit of its words is 409 DECISION_CHANGED, and a
// version that marks it replaced is 404 TARGET_NOT_FOUND, each with no agreement and no decision.kept
// written.
//
// The agent's write stops at its artifact.version, holding the issue's owner lock, behind a
// transaction of the test's own (holdAgentVersionEvents). The Keep, posted with the sum the
// decision read before the write, queues behind the write, and the test's transaction then lets
// the write go on and commit.
//
// A settlement also takes the issue's owner lock, so a count across the database can mistake it
// for the Keep. Each case drains settlements first and watches the Keep's own pinned backend
// (oneConnectionHandler and storetest.WaitForQueuedBehind), failing if it answers before queuing.
func TestAKeepThatWaitsBehindAWriteOfItsDecisionReadsItAgain(t *testing.T) {
	t.Parallel()
	handler, database, deps, s := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)}})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	owner := "/api/v1/issues/" + issue.Key + "/artifacts"
	apitest.RequireAgentWrite(t, "the agent's decisions", apitest.SessionRequest(t, handler, http.MethodPost, owner, map[string]any{
		"name": "choices.md", "content": apitest.KeptDocument, "actor": apitest.SessionActor(),
	}), http.StatusCreated)
	choices := apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md")
	read := func() displaymodel.Decision {
		t.Helper()
		document, err := api.ServerLoadArtifactForTest(s, ctx, database.Pool, choices.Id)
		if err != nil {
			t.Fatalf("load choices.md: %v", err)
		}
		decision, found, err := api.ServerReadDecisionNodeForTest(s, ctx, database.Pool, model.Actor{Kind: "user", ID: "alice"}, document, "d1")
		if err != nil || !found {
			t.Fatalf("read the decision d1: found %t, %v", found, err)
		}
		return decision
	}
	if _, err := database.Pool.Exec(ctx, holdAgentVersionEvents); err != nil {
		t.Fatalf("install the trigger that holds the agent's versions: %v", err)
	}
	keepHandler, keepPID := testserver.OneConnectionHandler(t, deps)

	for _, race := range []struct {
		what, method string
		request      func() (string, map[string]any)
		status       int
		code         string
		want         int
	}{
		{
			method: http.MethodPost,
			what:   "an edit of its words",
			request: func() (string, map[string]any) {
				return "/api/v1/artifacts/" + choices.Id + "/edits", map[string]any{
					"actor": apitest.SessionActor(), "ops": []map[string]string{apitest.ReplaceOp(apitest.KeptWords, "We ship gRPC first.")},
				}
			},
			status: http.StatusConflict, code: "DECISION_CHANGED", want: http.StatusOK,
		},
		{
			what:   "a delete of its document",
			method: http.MethodDelete,
			request: func() (string, map[string]any) {
				return "/api/v1/artifacts/" + choices.Id, map[string]any{"actor": apitest.SessionActor()}
			},
			status: http.StatusGone, code: "ARTIFACT_DELETED", want: http.StatusNoContent,
		},
		{
			method: http.MethodPost,
			what:   "a version that marks it replaced",
			request: func() (string, map[string]any) {
				return owner, map[string]any{
					"name": "choices.md", "actor": apitest.SessionActor(), "precondition": apitest.UploadBaseNamed(t, handler, owner, "choices.md"),
					"delete_count": 1,
					"content": "::::decision{#d1 replaced=\"true\"}\nWe ship gRPC first.\n\n:::reading{#g1}\n" + apitest.KeptReading + "\n:::\n::::\n\n" +
						":::decision{#d2 replaced=\"true\"}\nWe shipped gRPC first.\n:::\n",
				}
			},
			status: http.StatusNotFound, code: "TARGET_NOT_FOUND", want: http.StatusCreated,
		},
	} {
		testserver.AwaitSettledDocuments(t, database)
		before := read()
		if before.Replaced {
			t.Fatalf("before %s d1 reads replaced; this case needs a decision a Keep acts on", race.what)
		}
		path, body := race.request()
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction that holds %s: %v", race.what, err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(1150019)`); err != nil {
			t.Fatalf("take the key %s waits on: %v", race.what, err)
		}
		written := make(chan *httptest.ResponseRecorder, 1)
		go func() { written <- apitest.SessionRequest(t, handler, race.method, path, body) }()
		apitest.WaitForDatabaseLocks(t, holder, 1)
		kept := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			kept <- apitest.DispatchRequest(t, keepHandler, http.MethodPost, "/api/v1/artifacts/"+choices.Id+"/blocks/d1/keep",
				map[string]any{"text_sha256": before.TextSHA256}, "alice")
		}()
		if answer, early := storetest.WaitForQueuedBehind(t, holder, keepPID, kept); early {
			t.Fatalf("the Keep answered %d before it queued behind %s: %s", answer.Code, race.what, answer.Body.String())
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("let %s go on: %v", race.what, err)
		}
		write := testwait.Receive(t, race.what+" to answer after it was let go", written)
		apitest.RequireAgentWrite(t, race.what, write, race.want)
		keep := testwait.Receive(t, "the Keep that waited behind "+race.what+" to answer after the write committed", kept)
		if keep.Code != race.status || !strings.Contains(keep.Body.String(), race.code) {
			t.Fatalf("the Keep that waited behind %s answers status=%d body=%s, want %d %s", race.what, keep.Code, keep.Body.String(), race.status, race.code)
		}
		var rows, events int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from agreements where artifact_id = $1::text::uuid),
			       (select count(*) from events where type = 'decision.kept' and payload->>'artifact_id' = $1::text)
		`, choices.Id).Scan(&rows, &events); err != nil || rows != 0 || events != 0 {
			t.Fatalf("after the Keep that waited behind %s choices.md holds %d agreements and %d decision.kept events (%v), want none",
				race.what, rows, events, err)
		}
		if race.method == http.MethodDelete {
			apitest.RestoredDocument(t, handler, choices.Id)
		}
	}
}
