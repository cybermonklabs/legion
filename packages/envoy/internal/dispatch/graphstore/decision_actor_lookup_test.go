package graphstore

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The definer can recover an opaque actor id, never a hidden source, another author's reserved
// source, an arbitrary relation or a retracted identity. Source-eligibility controls call it directly
// as the request role, without the API's explicit author predicate in front of it.
//
// Red control: replace the lookup's caller-role check with not dispatch_request_role(). The
// definer then sees its owner's current_user, and bob reads hidden and author-reserved sources.
// Using dispatch_caller_reads_every_row for that whole bypass instead exposes the reserved
// source on the all-public path. Removing the non-request bypass breaks the owner controls.
func TestTheDecisionActorLookupAdmitsOnlyReadableSourcesAndStandingActors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full');
		insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private')`)
	alice := model.Actor{Kind: "user", ID: "Alice"}
	at := time.Now().UTC().Truncate(time.Microsecond)
	// The reserved source is the one block a release stores reserved for its author: a finding of
	// a lens, a node of kind block at its FindingID (#4193 admits it as lens_block), with
	// visibility 'author' in its graph_nodes row. It is inserted as that row directly, since this
	// package's test binary admits no lens_block (AdmitAuthorOnly is the read registry's), and the
	// lookup reads the row's visibility column alone.
	const visible, hidden, reserved, target, older = "PUB/choices#visible", "PRIV/choices#hidden", "lens/0d5e1c0a-0000-4000-8000-000000000001#reserved", "ses_hidden_decider", "ses_older_decider"
	for _, source := range []struct{ id, project string }{{visible, "PUB"}, {hidden, "PRIV"}} {
		writeNode(t, ctx, database, Node{Kind: "block", ID: source.id, Supertag: "decision", Visibility: VisibilityProject,
			State: StateLive, Project: source.project, MadeAt: at, MadeBy: alice, SourceEvent: NoEvent})
	}
	exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
		values ('block', $1, 'block', $2, $3, $4, '{"kind":"user","id":"Alice"}'::jsonb, $5, 'PUB')`,
		reserved, VisibilityAuthor, StateLive, at, NoEvent)
	for _, id := range []string{target, older} {
		writeNode(t, ctx, database, Node{Kind: KindSession, ID: id, Supertag: KindSession, Visibility: VisibilityProject,
			State: StateLive, MadeAt: at, MadeBy: alice, SourceEvent: NoEvent})
	}
	exec(`insert into session_projects (session_id, project_key, first_at) values ($1, 'PRIV', now())`, target)
	exec(`insert into session_projects_filled default values`)
	appendRelation := func(source, relation, kind, id string, asserted bool) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := Write(ctx, tx, nil, []Tuple{{FromKind: "block", FromID: source, Kind: relation,
			ToKind: kind, ToID: id, At: at, Who: alice, SourceEvent: NoEvent, Asserted: asserted}}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, source := range []string{visible, hidden, reserved} {
		appendRelation(source, TupleDecidedBy, KindSession, target, true)
	}
	appendRelation(visible, TupleAuthoredBy, KindSession, target, true)
	appendRelation(visible, "shaped", KindSession, target, true)
	// A retained tuple without a source node must not turn an absent source into a lookup.
	appendRelation("PUB/choices#missing", TupleDecidedBy, KindSession, target, true)
	request := storetest.Request(t, database)
	viewer := func(login string, allPublic bool) model.Viewer {
		sees := []string{"PUB"}
		if login == "alice" {
			sees = []string{"PRIV", "PUB"}
		}
		return model.Viewer{Person: login, Open: true, AnyPrivate: !allPublic, Sees: sees,
			Credential: model.CallerCredentialOf(model.BrowserActor(login))}
	}
	read := func(login, source, relation, want string, allPublic bool) {
		t.Helper()
		viewed := store.WithViewer(ctx, viewer(login, allPublic))
		var raw []byte
		err := request.Pool.QueryRow(viewed, `select row_to_json(actor) from
			public.dispatch_decision_actor_relations('block', $1, $2) actor`, source, relation).Scan(&raw)
		if want == "" {
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("%s reads %s of %s: %s (%v), want no row", login, relation, source, raw, err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]string
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got["kind"] != KindSession || got["id"] != want {
			t.Errorf("%s reads %s, want only session kind/id %s", login, raw, want)
		}
	}
	// Background and owner reads keep their policy bypass without a request viewer.
	for _, source := range []string{hidden, reserved} {
		var kind, id string
		err := database.Pool.QueryRow(ctx, `select kind, id from
			public.dispatch_decision_actor_relations('block', $1, $2)`, source, TupleDecidedBy).Scan(&kind, &id)
		if err != nil || kind != KindSession || id != target {
			t.Errorf("owner reads %s: %s/%s (%v), want only session/%s", source, kind, id, err, target)
		}
	}
	asBob := store.WithViewer(ctx, viewer("bob", false))
	var role, callerRole string
	var requestRole bool
	var targetRows int
	if err := request.Pool.QueryRow(asBob, `select current_user, current_setting('role', true), public.dispatch_request_role(),
		(select count(*) from graph_nodes where kind = 'session' and id = $1)`, target).Scan(&role, &callerRole, &requestRole, &targetRows); err != nil || role != "dispatch_app" || callerRole != "dispatch_app" || !requestRole || targetRows != 0 {
		t.Fatalf("direct control: role=%s caller role=%s request=%t target rows=%d (%v), want dispatch_app, dispatch_app, true, zero", role, callerRole, requestRole, targetRows, err)
	}
	read("bob", visible, TupleDecidedBy, target, false)
	read("bob", visible, TupleAuthoredBy, target, false)
	read("bob", hidden, TupleDecidedBy, "", false)
	read("alice", hidden, TupleDecidedBy, target, false)
	read("bob", reserved, TupleDecidedBy, "", false)
	read("alice", reserved, TupleDecidedBy, target, false)
	read("bob", visible, "shaped", "", false)
	read("bob", "PUB/choices#missing", TupleDecidedBy, "", false)
	// Newest-per-end first, then asserted, then newest standing actor: neither the last
	// assertion of a retracted end nor the last tuple regardless of its assertion may win.
	appendRelation(visible, TupleDecidedBy, KindSession, older, true)
	read("bob", visible, TupleDecidedBy, older, false)
	appendRelation(visible, TupleDecidedBy, KindSession, older, false)
	read("bob", visible, TupleDecidedBy, target, false)
	appendRelation(visible, TupleDecidedBy, KindSession, target, false)
	read("bob", visible, TupleDecidedBy, "", false)
	appendRelation(visible, TupleDecidedBy, "block", hidden, true)
	read("bob", visible, TupleDecidedBy, "", false)
	// The all-public fast path must not erase author reservation at the lookup's own boundary.
	exec(`update projects set visibility = 'public' where key = 'PRIV'`)
	read("bob", hidden, TupleDecidedBy, target, true)
	read("bob", reserved, TupleDecidedBy, "", true)
	read("alice", reserved, TupleDecidedBy, target, true)
}
