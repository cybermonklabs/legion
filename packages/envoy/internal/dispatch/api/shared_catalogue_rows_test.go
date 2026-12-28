package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// sharedCatalogueNodeMisses each make an entry or a source miss one term, in the stored columns of its row.
var sharedCatalogueNodeMisses = []struct{ name, stored string }{
	{"unseen-project", `subject_project = 'CATUNSEEN', owner = null, subject_parties = null`},
	{"project-beside-owner", `subject_project = 'CATUNSEEN'`},
	{"scope-project", `project_key = 'CATUNSEEN'`},
	{"scope-party", `parties = '{bob@example.com}'`},
	{"person", `owner = 'person:bob@example.com', subject_parties = '{person:bob@example.com}'`},
	{"session", `owner = 'session:bob-session', subject_parties = '{person:bob@example.com}'`},
	{"author", `visibility = 'author'`},
	{"target-project", `target_project_keys = '{CATUNSEEN}'`},
	{"target-owner", `target_owner_required = true`},
	{"copied-unseen-project", `copied_project_keys = '{CATUNSEEN}'`},
	{"copied-seen-project", `copied_project_keys = '{CATALOGUE}'`},
	{"copied-person", `copied_owner_required = true, copied_parties = '{person:bob@example.com}'`},
	{"copied-member", `copied_owner_required = true, copied_parties = '{person:catalogue-limited@example.com}'`},
	{"unfilled", `owner = null, subject_parties = null`},
	{"gone", `state = 'gone'`},
}

// sharedCatalogueRowMisses do so for the words of an entry and for the relation to its source. The source has the terms
// of its own row alone, so it stays in the catalogue while the relation that names it does not.
var sharedCatalogueRowMisses = []struct{ name, stored string }{
	{"row-project", `project_key = 'CATUNSEEN'`},
	{"row-person", `owner = 'person:bob@example.com', parties = '{person:bob@example.com}'`},
	{"row-target-project", `target_project_keys = '{CATUNSEEN}'`},
	{"row-copied-project", `copied_project_keys = '{CATALOGUE}'`},
	{"row-copied-member", `copied_owner_required = true, copied_parties = '{person:catalogue-limited@example.com}'`},
	{"row-unfilled", `owner = null, parties = null`},
}

func (f *sharedCatalogueFixture) seedExcluded(t *testing.T) {
	t.Helper()
	keylesstest.DropConstraints(t, f.tour.database.Pool)
	exclude := func(kind, id, reason string) {
		f.denied = append(f.denied, sharedCatalogueNode{kind: kind, id: id, reason: reason})
	}
	admit := func(kind, id, reason string) {
		f.readable = append(f.readable, sharedCatalogueNode{kind: kind, id: id, reason: reason})
	}
	for _, miss := range sharedCatalogueNodeMisses {
		entry, entryOfSource := miss.name+"-entry", miss.name+"-source"
		named := f.add(t, entry)
		f.restamp(t, `update graph_nodes set `+miss.stored+` where kind = 'lens_kind' and id = $1`, entry)
		exclude("lens_kind", entry, "an entry that misses "+miss.name)
		exclude("constraint", named, "a source that only an entry that misses "+miss.name+" names")

		source := f.add(t, entryOfSource)
		f.restamp(t, `update graph_nodes set `+miss.stored+` where kind = 'constraint' and id = $1`, source)
		admit("lens_kind", entryOfSource, "the entry of a source that misses "+miss.name)
		exclude("constraint", source, "a source that misses "+miss.name)
	}
	for _, miss := range sharedCatalogueRowMisses {
		named := f.add(t, miss.name)
		f.restamp(t, `update graph_tuples set `+miss.stored+` where from_kind = 'lens_kind' and from_id = $1 and kind in ('words', 'constrained_by')`, miss.name)
		admit("lens_kind", miss.name, "the entry of rows that miss "+miss.name)
		admit("constraint", named, "a source that an entry names by a relation that misses "+miss.name)
		f.protectedRows = append(f.protectedRows, f.rowsOf(t, miss.name, "words", "constrained_by")...)
	}

	f.add(t, "reworded")
	f.protectedRows = append(f.protectedRows, f.rowsOf(t, "reworded", "words")...)
	f.restate(t, "reworded", "words", "The later words", true)

	exclude("constraint", f.unnamedSource(t), "a source that no entry names")
	retracted := f.add(t, "retracted")
	f.restate(t, "retracted", "constrained_by", retracted, false)
	exclude("constraint", retracted, "a source whose relation is retracted")
	hidden := f.add(t, "hidden-retraction")
	f.restate(t, "hidden-retraction", "constrained_by", hidden, false)
	f.restamp(t, `update graph_tuples set owner = 'person:bob@example.com', parties = '{person:bob@example.com}' where from_kind = 'lens_kind' and from_id = $1 and not asserted`, "hidden-retraction")
	exclude("constraint", hidden, "a source whose relation is retracted by a record that the member may not see")
	again := f.add(t, "named-again")
	f.restate(t, "named-again", "constrained_by", again, false)
	f.restate(t, "named-again", "constrained_by", again, true)
	admit("constraint", again, "a source that is named again after a retraction")

	named := f.add(t, "seen-project")
	f.restamp(t, `update graph_nodes set subject_project = 'CATALOGUE', owner = null, subject_parties = null where kind = 'lens_kind' and id = $1`, "seen-project")
	admit("lens_kind", "seen-project", "an entry of a project that the member sees")
	exclude("constraint", named, "a source that only an entry of a project names")

	kinds, ids := make([]string, len(f.denied)), make([]string, len(f.denied))
	for index, node := range f.denied {
		kinds[index], ids[index] = node.kind, node.id
	}
	related, err := f.tour.database.Pool.Exec(t.Context(), `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'lens', $1::text, case named.kind when 'lens_kind' then 'has_kind' else 'constrained_by' end, named.kind, named.id,
			now(), '{"kind": "user", "id": "alice"}'::jsonb, 0
		from unnest($2::text[], $3::text[]) named(kind, id)`, f.probeLens, kinds, ids)
	if err != nil || related.RowsAffected() != int64(len(f.denied)) {
		t.Fatalf("relate a lens that the member sees to each excluded node: %d rows of %d, %v", related.RowsAffected(), len(f.denied), err)
	}
}

// restamp changes stored keys as no trigger would, so that a row misses one term and no other.
func (f *sharedCatalogueFixture) restamp(t *testing.T, update, id string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), f.tour.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		result, err := tx.Exec(t.Context(), update, id)
		if err == nil && result.RowsAffected() == 0 {
			t.Fatalf("%s changes no row of %s", update, id)
		}
		return err
	}); err != nil {
		t.Fatalf("%s: %v", update, err)
	}
}

func (f *sharedCatalogueFixture) rowsOf(t *testing.T, entry string, kinds ...string) []int64 {
	t.Helper()
	rows, err := f.tour.database.Pool.Query(t.Context(), `select seq from graph_tuples where from_kind = 'lens_kind' and from_id = $1 and kind = any($2) order by seq`, entry, kinds)
	if err != nil {
		t.Fatal(err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(held) != len(kinds) {
		t.Fatalf("%s holds the rows %v for %v: %v", entry, held, kinds, err)
	}
	return held
}

// restate appends a newer record of an entry's value or relation, as the append-only store changes one.
func (f *sharedCatalogueFixture) restate(t *testing.T, entry, kind, to string, asserted bool) {
	t.Helper()
	appended, err := f.tour.database.Pool.Exec(t.Context(), `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select from_kind, from_id, kind, to_kind, $3::text, now(), who, source_event, $4::boolean
		from graph_tuples where from_kind = 'lens_kind' and from_id = $1 and kind = $2
		order by seq desc limit 1`, entry, kind, to, asserted)
	if err != nil || appended.RowsAffected() != 1 {
		t.Fatalf("restate the %s of %s: %d rows, %v", kind, entry, appended.RowsAffected(), err)
	}
}

func (f *sharedCatalogueFixture) unnamedSource(t *testing.T) string {
	t.Helper()
	source := graphstore.Node{
		Kind: graphstore.KindConstraint, ID: uuid.NewString(), Supertag: graphstore.KindConstraint,
		Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
		Attributes: graphstore.ConstraintAttributes{Standard: "A source of no entry", Reference: "Its reference"},
		MadeAt:     time.Now().UTC(), MadeBy: model.Actor{Kind: "system", ID: "lens-kind-add"}, SourceEvent: graphstore.NoEvent,
	}
	values, err := graphstore.AttributeTuples(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), f.tour.database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(t.Context(), tx, []graphstore.Node{source}, values)
	}); err != nil {
		t.Fatal(err)
	}
	return source.ID
}

func requireSharedCatalogueMissing(t *testing.T, what string, got *httptest.ResponseRecorder, id string, missing *httptest.ResponseRecorder, missingID string) {
	t.Helper()
	const named = "<named>"
	if got.Code != missing.Code || strings.ReplaceAll(got.Body.String(), id, named) != strings.ReplaceAll(missing.Body.String(), missingID, named) {
		t.Errorf("%s answers %d %s, want the answer of a missing one, %d %s", what, got.Code, got.Body.String(), missing.Code, missing.Body.String())
	}
}

// probes read a node, project it as a cited target and try it as the target of a relation that the member may write.
func (f *sharedCatalogueFixture) probes(t *testing.T, as tourCaller, node sharedCatalogueNode) map[string]*httptest.ResponseRecorder {
	t.Helper()
	probes := map[string]*httptest.ResponseRecorder{
		"read":      f.call(t, as, http.MethodGet, "/api/v1/references?"+url.Values{"from": {node.address()}, "view": {"node"}}.Encode(), nil),
		"projected": f.call(t, as, http.MethodGet, "/api/v1/reference-targets?"+url.Values{"ref": {node.address()}}.Encode(), nil),
	}
	if node.kind == "lens_kind" {
		probes["used"] = f.call(t, as, http.MethodPost, "/api/v1/issues/"+f.issue+"/lenses", map[string]any{"on": "dispatch://" + f.issue, "kind": node.id})
	} else {
		probes["used"] = f.point(t, as, f.issue, f.requirement, map[string]any{"kind": "constrained_by", "action": "append", "to": node.address()})
	}
	return probes
}

func (f *sharedCatalogueFixture) excluded(t *testing.T, as tourCaller) {
	t.Helper()
	before := f.state(t)
	missing := map[string]sharedCatalogueNode{
		"lens_kind":  {kind: "lens_kind", id: "no-such-kind"},
		"constraint": {kind: "constraint", id: "00000000-0000-4000-8000-0000000000ff"},
	}
	answers := map[string]map[string]*httptest.ResponseRecorder{}
	for kind, node := range missing {
		answers[kind] = f.probes(t, as, node)
		for _, refused := range []string{"read", "used"} {
			if code := answers[kind][refused].Code; code < 400 || code >= 500 {
				t.Fatalf("a missing %s is %s with status %d, want a refusal", kind, refused, code)
			}
		}
	}
	for _, node := range f.denied {
		for name, got := range f.probes(t, as, node) {
			requireSharedCatalogueMissing(t, node.reason+", "+name, got, node.id, answers[node.kind][name], missing[node.kind].id)
		}
	}
	for _, node := range f.readable {
		f.requireNode(t, as, node)
	}
	for _, miss := range sharedCatalogueRowMisses {
		for _, version := range []string{"v1", "v2"} {
			if ends := f.edges(t, as, version, "dispatch://lens_kind/"+miss.name, "constrained_by"); len(ends) != 0 {
				t.Errorf("the member reads the relation of the entry %s to its source at %v on %s, want no relation and the source alone", miss.name, ends, version)
			}
		}
	}

	probe := "dispatch://lens/" + f.probeLens
	if ends := f.edges(t, as, "v1", probe, "has_kind,constrained_by"); !slices.Equal(ends, []string{sharedCatalogueEntry}) {
		t.Errorf("the member reads the relations of a lens at %v, want its built-in entry alone", ends)
	}

	unseen, absent := "dispatch://lens/"+f.unseenLens, uuid.NewString()
	read := func(lens string) *httptest.ResponseRecorder {
		return f.call(t, as, http.MethodGet, "/api/v1/references?"+url.Values{"from": {lens}, "kind": {"has_kind"}}.Encode(), nil)
	}
	requireSharedCatalogueMissing(t, "the relation of an unseen lens to a built-in entry", read(unseen), f.unseenLens, read("dispatch://lens/"+absent), absent)
	for _, issue := range []string{f.issue, f.unseenIssue} {
		move := map[string]any{"kind": "has_kind", "action": "retarget", "from": sharedCatalogueEntry, "to": sharedCatalogueOther}
		requireSharedCatalogueMissing(t, "a write of an unseen lens on "+issue,
			f.point(t, as, issue, unseen, move), f.unseenLens, f.point(t, as, issue, "dispatch://lens/"+absent, move), absent)
	}

	priorities := f.call(t, as, http.MethodGet, "/api/v1/priorities", nil)
	requireSharedCatalogueStatus(t, "list the priorities", priorities, http.StatusOK)
	if strings.Contains(priorities.Body.String(), "catalogue-priority") {
		t.Errorf("the member reads a priority of the deployment: %s", priorities.Body.String())
	}
	f.requireState(t, before)
}

func (f *sharedCatalogueFixture) rawExcluded(t *testing.T) {
	t.Helper()
	const shown = `
		with named as materialized (
			select kind, id, reason from unnest($1::text[], $2::text[], $3::text[]) given(kind, id, reason)
		), related as materialized (
			select 'the row ' as what, from_kind, from_id, kind, to_kind, to_id from graph_tuples
			union all
			select 'the edge ', from_kind, from_id, kind, to_kind, to_id from graph_edges
		)
		select named.reason || ': its node' from named join graph_nodes n on n.kind = named.kind and n.id = named.id
		union all
		select named.reason || ': ' || r.what || r.kind || ' of ' || r.from_kind || '/' || r.from_id || ' at ' || r.to_kind || '/' || r.to_id
		from named join related r
			on r.from_kind = named.kind and r.from_id = named.id or r.to_kind = named.kind and r.to_id = named.id`
	read := func(tx pgx.Tx, nodes []sharedCatalogueNode) []string {
		var kinds, ids, reasons []string
		for _, node := range nodes {
			kinds, ids, reasons = append(kinds, node.kind), append(ids, node.id), append(reasons, node.reason)
		}
		rows, err := tx.Query(t.Context(), shown, kinds, ids, reasons)
		if err != nil {
			t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	f.under(t, &store.Viewer{Person: "alice", Sees: []string{"CATALOGUE", "CATOTHER", "CATUNSEEN"}, Open: true}, func(tx pgx.Tx) {
		edge := "an entry that misses copied-seen-project: the edge has_kind of lens/" + f.probeLens + " at lens_kind/copied-seen-project-entry"
		if found := read(tx, f.denied); !slices.Contains(found, edge) {
			t.Errorf("a full member does not read %s, so its absence for a limited one proves nothing of the view", edge)
		}
	})
	f.under(t, &sharedCatalogueViewer, func(tx pgx.Tx) {
		for _, found := range read(tx, f.denied) {
			t.Errorf("the member reads %s", found)
		}
		found := read(tx, f.readable)
		for _, node := range f.readable {
			if !slices.Contains(found, node.reason+": its node") {
				t.Errorf("the member does not read %s", node.reason)
			}
		}

		entries := make([]string, len(sharedCatalogueRowMisses))
		for index, miss := range sharedCatalogueRowMisses {
			entries[index] = miss.name
		}
		var protected, edges, unseen int
		if err := tx.QueryRow(t.Context(), `select (select count(*) from graph_tuples where seq = any($1)),
			(select count(*) from graph_edges where from_kind = 'lens_kind' and from_id = any($2) and kind = 'constrained_by'),
			(select count(*) from graph_tuples where from_kind = 'lens' and from_id = $3)`, f.protectedRows, entries, f.unseenLens).Scan(&protected, &edges, &unseen); err != nil {
			t.Fatal(err)
		}
		if protected != 0 || edges != 0 || unseen != 0 {
			t.Errorf("the member reads %d protected or replaced rows of readable entries, %d edges of protected relations and %d rows of an unseen lens, want none", protected, edges, unseen)
		}

		relate := func(lens string, node sharedCatalogueNode) error {
			attempt, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer attempt.Rollback(t.Context())
			_, err = attempt.Exec(t.Context(), `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('lens', $1, case $2::text when 'lens_kind' then 'has_kind' else 'constrained_by' end, $2::text, $3, now(),
					jsonb_build_object('kind', 'user', 'id', $4::text), 0)`, lens, node.kind, node.id, sharedCatalogueMember)
			return err
		}
		entry, source := sharedCatalogueNode{kind: "lens_kind", id: "botec"}, sharedCatalogueNode{kind: "constraint", id: f.source}
		for _, node := range slices.Concat([]sharedCatalogueNode{entry, source}, f.readable) {
			if err := relate(f.probeLens, node); err != nil {
				t.Errorf("the member cannot relate a lens to %s (%s): %v", node.address(), node.reason, err)
			}
		}
		for _, node := range f.denied {
			if err := relate(f.probeLens, node); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("a relation to %s answers %v, want a refusal of row security", node.reason, err)
			}
		}
		if err := relate(f.unseenLens, entry); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("a relation of an unseen lens to a built-in entry answers %v, want a refusal of row security", err)
		}
	})
}

// sharedCatalogueCensus gives each relation of the row-security registry one outcome. A table that can hold a row of the
// deployment, or a relation that ends at one, is a subtest: it plants such a row and reads it under the request role as a
// limited and as a full member. A row about a repository has no owner, and the issues that claim its pull requests decide
// who reads it, so such a table gets a row for each way that a limited member must not read it. Any other table that
// stores no owner fails as unproved, since no row planted in it can say whose it is. A project table gets a row of a
// project the member cannot see, so a view that reads it can name that proof. A partition is read by its own name, under
// its own policy. A table that is closed to requests refuses both members, or shows neither a row where a request keeps the
// right to read it. A view holds no row and shows those of its tables, so it is proved only where it reads them as its
// caller and each of them is. The other tables can hold no such row by their class and are logged by name. One node of
// each other kind follows.
//
// The rows are synthetic: they hold stored keys alone, in a database of the census's own whose constraints and triggers
// are off, so the census shows what a policy answers for the keys and not that a writer stores them.
func sharedCatalogueCensus(t *testing.T, private bool) {
	t.Helper()
	database := storetest.Open(t)
	breakSharedCatalogue(t, database)
	visibility := "public"
	if private {
		visibility = "private"
	}
	seedExec(t, database, "the census's projects", `insert into projects (key, name, default_assignee, visibility)
		values ('CATALOGUE', 'Seen', 'alice', 'public'), ('CATPRIVATE', 'Unrelated', 'alice', $1)`, visibility)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	if _, err := graphstore.AddLensKind(t.Context(), tx, graphstore.LensKind{ID: "census", Words: "Census", Source: "Its source", Reference: "Its reference"}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// The policy of a Going request's posts asks for the request too, so a post is planted under one that both members read.
	var request string
	if err := tx.QueryRow(t.Context(), `insert into going_requests (author, project, words, ends_at)
		values ('{"kind":"user","id":"alice"}', 'CATALOGUE', 'Census', now()) returning quote_literal(id::text)`).Scan(&request); err != nil {
		t.Fatal(err)
	}

	type held struct {
		columns                             []string
		secured, shuts, refuses, restricted bool
	}
	tables := map[string]held{}
	rows, err := tx.Query(t.Context(), `
		select c.relname::text,
			array(select a.attname::text from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and a.attgenerated = ''),
			c.relrowsecurity,
			exists (select from pg_policy p where p.polrelid = c.oid and p.polname = $1 and pg_get_expr(p.polqual, p.polrelid) = 'false'),
			not has_table_privilege('dispatch_app', c.oid, 'SELECT'),
			exists (select from pg_policy p where p.polrelid = c.oid and not p.polpermissive)
		from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')`, store.RowSecurityPolicyName)
	if err != nil {
		t.Fatal(err)
	}
	var name string
	var table held
	if _, err := pgx.ForEachRow(rows, []any{&name, &table.columns, &table.secured, &table.shuts, &table.refuses, &table.restricted}, func() error {
		tables[name] = held{columns: slices.Clone(table.columns), secured: table.secured, shuts: table.shuts, refuses: table.refuses, restricted: table.restricted}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	proved := map[string]bool{}
	var never, views []string
	for _, name := range slices.Sorted(maps.Keys(store.RowSecurityClasses)) {
		entry, owned := store.RowSecurityClasses[name], store.RowSecurityClasses.HoldsOwner(name)
		searched := len(entry.CustomKeyColumns) != 0
		if entry.View {
			views = append(views, name)
			continue
		}
		if entry.PartitionOf == "" && !owned && !searched && !entry.HasTargets() && entry.Class != store.RowSecurityProject && !tables[name].shuts {
			never = append(never, name)
			proved[name] = entry.Class == store.RowSecurityNone
			continue
		}
		t.Run(name, func(t *testing.T) {
			defer func() { proved[name] = !t.Failed() }()
			table := tables[name]
			holds := func(column string) bool { return slices.Contains(table.columns, column) }
			hidden, want := "0", "1"
			if table.refuses {
				hidden = "SQLSTATE " + pgerrcode.InsufficientPrivilege
			}
			if table.shuts {
				want = hidden
			}
			plant := func(what, want string, stored map[string]string) {
				t.Helper()
				if table.restricted {
					stored["name"] = "'item'"
				}
				if _, named := stored["request_id"]; !named && name == "going_request_posts" {
					stored["request_id"] = request
				}
				maps.DeleteFunc(stored, func(column, _ string) bool { return !holds(column) })
				if limited, full := sharedCatalogueSeen(t, tx, name, stored); limited != hidden || full != want {
					t.Errorf("%s in %s (row security %t): a limited member reads %s and a full member %s, want %s and %s", what, name, table.secured, limited, full, hidden, want)
				}
			}
			switch {
			case searched:
				plant("a search that the deployment made", want, map[string]string{
					"filter_project_keys": "'{CATALOGUE}'", "filter_projects_truncated": "false", "maker_key": "'deployment'",
				})
			case owned && holds("owner"):
				plant("a row that the deployment owns", want, sharedCatalogueOwned(entry))
			case owned && table.shuts:
				plant("a row of any owner", want, sharedCatalogueOwned(entry))
			case entry.SourceRule && holds("source_rule_required"):
				about := func(projects, ruled, unread string) map[string]string {
					return map[string]string{
						"repo": "'census/unmapped'", "target_project_keys": projects, "target_owner_required": "false", "target_parties": "'{}'",
						"source_rule_required": ruled, "words_unread": unread,
					}
				}
				plant("a row about a repository whose words name no issue", want, about("'{}'", "true", "false"))
				plant("a row about a repository whose words are not read", want, about("'{}'", "true", "true"))
				plant("a row about a repository whose words name an issue of no project", want, about("'{}'", "false", "false"))
				plant("a row about a repository that a project the member cannot see claims", want, about("'{CATPRIVATE}'", "false", "false"))
				plant("a row about a repository that is not filled", want, about("null", "null", "null"))
			case owned:
				t.Errorf("unproved ownership: %s can hold a row of the deployment and stores no owner", name)
			case entry.Class == store.RowSecurityProject:
				plant("a row of a project the member cannot see", want, map[string]string{entry.KeyColumn(): "'CATPRIVATE'"})
			case entry.PartitionOf != "":
				plant("a row of no project", want, map[string]string{entry.KeyColumn(): "null"})
			case table.shuts:
				plant("any row", want, map[string]string{})
			}
			if entry.HasTargets() && !searched {
				if !holds("target_owner_required") {
					t.Fatalf("unproved ownership: %s can hold a relation that ends at a row of the deployment and stores no target owner", name)
				}
				plant("a relation that ends at a row of the deployment", want, sharedCatalogueRelated(entry))
			}
			if name == "going_request_posts" {
				orphan := sharedCatalogueOwned(entry)
				orphan["request_id"] = "gen_random_uuid()"
				plant("a post whose request nobody reads", "0", orphan)
			}
			if table.restricted {
				// Until a record of a Going request stores the protection of the item that it quotes, only a full member who
				// sees every project reads it.
				unrecorded := sharedCatalogueOwned(entry)
				unrecorded["target_owner_required"] = "null"
				plant("a row that stores no protection of the item it quotes", want, unrecorded)
				outside := want
				if private {
					outside = "0"
				}
				if seen := sharedCatalogueReads(t, tx, name, unrecorded, store.Viewer{Person: "outside@example.com", Sees: []string{"CATALOGUE"}, Open: true})[0]; seen != outside {
					t.Errorf("such a row in %s: a full member who does not see CATPRIVATE reads %s, want %s", name, seen, outside)
				}
			}
		})
	}
	t.Logf("%d tables hold no row of the deployment, by their class: %v", len(never), never)

	for _, name := range views {
		t.Run(name, func(t *testing.T) {
			type relation struct {
				Name          string
				View, Invoker bool
			}
			rows, err := tx.Query(t.Context(), `
				with recursive reached(oid) as (
					select c.oid from pg_class c where c.relnamespace = 'public'::regnamespace and c.relname = $1
					union
					select d.refobjid from reached r
					join pg_rewrite w on w.ev_class = r.oid
					join pg_depend d on d.classid = 'pg_rewrite'::regclass and d.objid = w.oid and d.refclassid = 'pg_class'::regclass
				)
				select c.relname::text, c.relkind = 'v',
					coalesce((select o.option_value::boolean from pg_options_to_table(c.reloptions) o where o.option_name = 'security_invoker'), false)
				from reached r join pg_class c on c.oid = r.oid order by c.relname`, name)
			if err != nil {
				t.Fatal(err)
			}
			reached, err := pgx.CollectRows(rows, pgx.RowToStructByPos[relation])
			if err != nil {
				t.Fatal(err)
			}
			var read, unproved []string
			for _, each := range reached {
				switch {
				case !each.View:
					read = append(read, each.Name)
					if !proved[each.Name] {
						unproved = append(unproved, each.Name)
					}
				case !each.Invoker:
					t.Errorf("unproved: %s reads its tables as its owner, whatever their policies say of its caller", each.Name)
				}
			}
			if len(read) == 0 || len(unproved) != 0 {
				t.Errorf("unproved: %s shows the rows of %v, and of those nothing proves %v closed to the member", name, read, unproved)
			}
		})
	}

	relation := func(kind, id string) map[string]string {
		stored := sharedCatalogueRelated(store.RowSecurityClasses["graph_tuples"])
		stored["to_kind"], stored["to_id"] = store.QuoteLiteral(kind), store.QuoteLiteral(id)
		return stored
	}
	if limited, _ := sharedCatalogueSeen(t, tx, "graph_tuples", relation("lens_kind", "census")); limited != "1" {
		t.Errorf("a limited member reads %s of a relation at an entry of the catalogue, want the 1 planted there", limited)
	}
	for _, kind := range refs.VisibilityKinds() {
		if kind == graphstore.KindLensKind || kind == graphstore.KindConstraint {
			continue
		}
		stored, id := refs.StoredKindOf(kind), "census"
		if kind == graphstore.KindLensBlock {
			id = "lens/census#census"
		}
		node := sharedCatalogueOwned(store.RowSecurityClasses["graph_nodes"])
		node["kind"], node["id"] = store.QuoteLiteral(stored), store.QuoteLiteral(id)
		if limited, full := sharedCatalogueSeen(t, tx, "graph_nodes", node); limited != "0" || full != "1" {
			t.Errorf("a %s node of the deployment: a limited member reads %s and a full member %s, want 0 and 1", kind, limited, full)
		}
		if limited, full := sharedCatalogueSeen(t, tx, "graph_tuples", relation(stored, id)); limited != "0" || full != "1" {
			t.Errorf("a relation at a %s node of the deployment: a limited member reads %s and a full member %s, want 0 and 1", kind, limited, full)
		}
	}
}

// sharedCatalogueOwned are the stored keys of a row that the deployment owns and nothing restricts, as SQL literals.
func sharedCatalogueOwned(entry store.RowSecurityTable) map[string]string {
	stored := map[string]string{
		entry.KeyColumn(): "null", "owner": "'deployment'", entry.PartiesColumn(): "'{}'",
		"target_owner_required": "false", "target_parties": "'{}'",
		"copied_project_keys": "'{}'", "copied_owner_required": "false", "copied_parties": "'{}'",
	}
	if entry.HasTargets() {
		stored[entry.TargetColumn()] = "''"
		if entry.EachTarget {
			stored[entry.TargetColumn()] = "'{}'"
		}
	}
	return stored
}

// sharedCatalogueRelated are those of a row of a project that the member sees, whose target the deployment owns.
func sharedCatalogueRelated(entry store.RowSecurityTable) map[string]string {
	stored := sharedCatalogueOwned(entry)
	stored[entry.KeyColumn()], stored["target_owner_required"] = "'CATALOGUE'", "true"
	delete(stored, "owner")
	delete(stored, entry.PartiesColumn())
	return stored
}

// sharedCatalogueSeen answers what a limited and a full member read of the row that sharedCatalogueReads plants.
func sharedCatalogueSeen(t *testing.T, tx pgx.Tx, table string, stored map[string]string) (limited, full string) {
	t.Helper()
	seen := sharedCatalogueReads(t, tx, table, stored,
		store.Viewer{Person: sharedCatalogueMember, Sees: []string{"CATALOGUE"}},
		store.Viewer{Person: "full@example.com", Sees: []string{"CATALOGUE", "CATPRIVATE"}, Open: true})
	return seen[0], seen[1]
}

// sharedCatalogueReads plants a row that holds stored alone and answers what each viewer reads of it under the request
// role: the number of rows, or the SQLSTATE that refuses the read. A policy reads the stored keys, so the constraints and
// triggers of the table are off while the row stands, and a partition stands apart from its table, whose bounds would
// refuse the row. A partitioned table without a default partition gets one for the row. A trigger that is always enabled
// fires in the replica role too, so the triggers are disabled besides.
func sharedCatalogueReads(t *testing.T, tx pgx.Tx, table string, stored map[string]string, viewers ...store.Viewer) []string {
	t.Helper()
	planting, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer planting.Rollback(t.Context())
	var relax string
	if err := planting.QueryRow(t.Context(), `
		select 'set local session_replication_role = replica;' || format('alter table public.%I disable trigger user;', c.relname)
			|| coalesce((select format('alter table public.%I detach partition public.%I;', p.relname, c.relname)
				from pg_inherits i join pg_class p on p.oid = i.inhparent where i.inhrelid = c.oid), '')
			|| coalesce((select string_agg(format('alter table public.%I drop constraint if exists %I cascade;', c.relname, k.conname), ' ')
				from pg_constraint k where k.conrelid = c.oid and k.contype in ('c', 'f', 'p', 'u', 'x')), '')
			|| coalesce((select string_agg(format('alter table public.%I alter column %I drop not null;', c.relname, a.attname), ' ')
				from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and a.attnotnull and a.attidentity = ''), '')
			|| case when (select partdefid from pg_partitioned_table where partrelid = c.oid) = 0
				then format('create table public.%I partition of public.%I default;', c.relname || '_census', c.relname) else '' end
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relname = $1`, table).Scan(&relax); err != nil {
		t.Fatalf("read the constraints of %s: %v", table, err)
	}
	if _, err := planting.Exec(t.Context(), relax); err != nil {
		t.Fatalf("take the constraints off %s: %v", table, err)
	}
	relation := pgx.Identifier{"public", table}.Sanitize()
	columns := slices.Sorted(maps.Keys(stored))
	named, values := make([]string, len(columns)), make([]string, len(columns))
	for index, column := range columns {
		named[index], values[index] = pgx.Identifier{column}.Sanitize(), stored[column]
	}
	insert := `insert into ` + relation + ` default values`
	if len(columns) != 0 {
		insert = `insert into ` + relation + ` (` + strings.Join(named, ", ") + `) values (` + strings.Join(values, ", ") + `)`
	}
	var place string
	if err := planting.QueryRow(t.Context(), insert+` returning ctid::text`).Scan(&place); err != nil {
		t.Fatalf("plant a row in %s: %v", table, err)
	}
	read := func(viewer store.Viewer) string {
		reading, err := planting.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer reading.Rollback(t.Context())
		if err := store.SetViewer(t.Context(), reading, viewer); err != nil {
			t.Fatal(err)
		}
		if _, err := reading.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			t.Fatal(err)
		}
		var count int
		err = reading.QueryRow(t.Context(), `select count(*) from `+relation+` where ctid = $1::tid`, place).Scan(&count)
		if store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			return "SQLSTATE " + pgerrcode.InsufficientPrivilege
		}
		if err != nil {
			t.Fatalf("read the row planted in %s: %v", table, err)
		}
		return strconv.Itoa(count)
	}
	seen := make([]string, len(viewers))
	for index, viewer := range viewers {
		seen[index] = read(viewer)
	}
	return seen
}
