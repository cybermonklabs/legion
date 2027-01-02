//go:build testhooks

package sharedcatalogue

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (f *sharedCatalogueFixture) uses(t *testing.T, as testserver.TourCaller, source string) {
	t.Helper()
	f.requireEntry(t, as, "botec", f.source)
	f.requireEntry(t, as, "five-whys", f.otherSource)

	lens := "dispatch://lens/" + f.lens(t, as, f.issue, "botec")
	f.requireEdge(t, as, lens, "has_kind", sharedCatalogueEntry)
	moved := f.point(t, as, f.issue, lens, map[string]any{"kind": "has_kind", "action": "retarget", "from": sharedCatalogueEntry, "to": sharedCatalogueOther})
	requireSharedCatalogueStatus(t, "retarget the lens to another entry", moved, http.StatusOK)
	f.requireEdge(t, as, lens, "has_kind", sharedCatalogueOther)

	written := f.call(t, as, http.MethodPost, "/api/v1/issues/"+f.issue+"/risks", map[string]any{
		"lens": "dispatch://lens/" + f.fullLens, "heading": "A source is lost", "early_warning": "A citation fails", "prevention": "Name the source",
	})
	requireSharedCatalogueStatus(t, "write a risk under a full member's pre-mortem", written, http.StatusCreated)
	risk := apitest.DecodeBody[issuekit.RiskWritten](t, written).Address
	read := f.call(t, as, http.MethodGet, "/api/v1/lenses?"+url.Values{"on": {"dispatch://" + f.issue}}.Encode(), nil)
	requireSharedCatalogueStatus(t, "read the lenses of the issue", read, http.StatusOK)
	var kind string
	var risks []string
	for _, held := range apitest.DecodeBody[graph.NodeLensesForTest](t, read).Lenses {
		if held.Address != "dispatch://lens/"+f.fullLens || held.Kind == nil {
			continue
		}
		kind = held.Kind.ID
		for _, each := range held.Risks {
			risks = append(risks, each.Address)
		}
	}
	if kind != "pre-mortem" || !slices.Contains(risks, risk) {
		t.Fatalf("the full member's pre-mortem reads without its kind or the member's risk: %s", read.Body.String())
	}

	f.requireConstrains(t, as, source)
}

func (f *sharedCatalogueFixture) requireEntry(t *testing.T, as testserver.TourCaller, id, source string) {
	t.Helper()
	entry, named := sharedCatalogueNode{kind: "lens_kind", id: id}, sharedCatalogueNode{kind: "constraint", id: source}
	f.requireNode(t, as, entry)
	f.requireNode(t, as, named)
	for _, path := range []string{"/api/v2/schema", "/api/v2/lens-kinds"} {
		response := f.call(t, as, http.MethodGet, path, nil)
		requireSharedCatalogueStatus(t, "read the catalogue at "+path, response, http.StatusOK)
		var entries []graphkit.LensKindReadForTest
		if path == "/api/v2/schema" {
			entries = apitest.DecodeBody[struct {
				LensKinds []graphkit.LensKindReadForTest `json:"lens_kinds"`
			}](t, response).LensKinds
		} else {
			entries = apitest.DecodeBody[graph.LensKindsReadForTest](t, response).Items
		}
		at := slices.IndexFunc(entries, func(read graphkit.LensKindReadForTest) bool { return read.ID == id })
		if at < 0 {
			t.Fatalf("the catalogue at %s holds no %s: %s", path, entry.address(), response.Body.String())
		}
		read, words, citation := entries[at], f.texts[entry.address()], f.texts[named.address()]
		if read.Ref != entry.address() || read.Words != words.words || len(read.Sources) != 1 ||
			read.Sources[0].ID != source || read.Sources[0].Ref != named.address() ||
			read.Sources[0].Standard != citation.words || read.Sources[0].Reference != citation.reference {
			t.Fatalf("the catalogue at %s reads %+v, want %s with words %q and source %s with standard %q and reference %q",
				path, read, entry.address(), words.words, named.address(), citation.words, citation.reference)
		}
	}
	f.requireEdge(t, as, entry.address(), "constrained_by", named.address())
	f.requireCurrentRows(t, entry, "constrained_by", "state", "visibility", "words")
	f.requireCurrentRows(t, named, "reference", "standard", "state", "visibility")
}

func (f *sharedCatalogueFixture) requireConstrains(t *testing.T, as testserver.TourCaller, source string) {
	t.Helper()
	address := "dispatch://constraint/" + source
	named := f.point(t, as, f.issue, f.requirement, map[string]any{"kind": "constrained_by", "action": "append", "to": address})
	requireSharedCatalogueStatus(t, "constrain the requirement by a shared source", named, http.StatusOK)
	f.requireEdge(t, as, "dispatch://"+f.issue+"/spec#b-r1", "constrained_by", address)
}

func (f *sharedCatalogueFixture) requireCurrentRows(t *testing.T, node sharedCatalogueNode, kinds ...string) {
	t.Helper()
	const newest = `select kind, max(seq) from graph_tuples where from_kind = $1 and from_id = $2 group by kind order by kind`
	const held = `select kind, seq from graph_tuples where from_kind = $1 and from_id = $2 order by kind, seq`
	type row struct {
		Kind string
		Seq  int64
	}
	rows, err := f.tour.Database.Pool.Query(t.Context(), newest, node.kind, node.id)
	if err != nil {
		t.Fatal(err)
	}
	want, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		t.Fatal(err)
	}
	f.under(t, &sharedCatalogueViewer, func(tx pgx.Tx) {
		rows, err := tx.Query(t.Context(), held, node.kind, node.id)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("the member reads the rows %v of %s (%v), want its current ones %v", got, node.address(), err, want)
		}
		read := make([]string, len(got))
		for index, each := range got {
			read[index] = each.Kind
		}
		if !slices.Equal(read, kinds) {
			t.Fatalf("the member reads the values and relations %v of %s, want %v", read, node.address(), kinds)
		}
	})
}

func (f *sharedCatalogueFixture) later(t *testing.T, as testserver.TourCaller) {
	t.Helper()
	id := "later-" + uuid.NewString()
	source := f.add(t, id)
	f.requireEntry(t, as, id, source)
	lens := "dispatch://lens/" + f.lens(t, as, f.issue, id)
	f.requireEdge(t, as, lens, "has_kind", "dispatch://lens_kind/"+id)
	f.requireConstrains(t, as, source)
}

func (f *sharedCatalogueFixture) forbiddenWrites(t *testing.T, as testserver.TourCaller) {
	t.Helper()
	before := f.state(t)
	source, other := "dispatch://constraint/"+f.source, "dispatch://constraint/"+f.otherSource
	for _, write := range []struct {
		name, path string
		body       map[string]any
	}{
		{"remove an entry", apitest.NodePath(sharedCatalogueEntry, "state"), map[string]any{"state": "gone"}},
		{"remove a source", apitest.NodePath(source, "state"), map[string]any{"state": "gone"}},
		{"give an entry another source", apitest.NodePath(sharedCatalogueEntry, "pointers"), map[string]any{"kind": "constrained_by", "action": "append", "to": other}},
		{"move an entry's source", apitest.NodePath(sharedCatalogueEntry, "pointers"), map[string]any{"kind": "constrained_by", "action": "retarget", "from": source, "to": other}},
		{"take an entry's source", apitest.NodePath(sharedCatalogueEntry, "pointers"), map[string]any{"kind": "constrained_by", "action": "retract", "to": source}},
	} {
		if response := f.call(t, as, http.MethodPost, "/api/v1/issues/"+f.issue+write.path, write.body); response.Code < 400 || response.Code >= 500 {
			t.Errorf("%s: status=%d body=%s, want a refusal", write.name, response.Code, response.Body.String())
		}
	}
	f.requireState(t, before)
}

func (f *sharedCatalogueFixture) rawForbiddenWrites(t *testing.T) {
	t.Helper()
	before := f.state(t)
	named := strings.NewReplacer("SOURCE", f.source, "OTHER", f.otherSource, "FORGED", uuid.NewString(), "MEMBER", sharedCatalogueMember)
	const node = `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values `
	const tuple = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values `
	for _, write := range []struct{ name, statement string }{
		{"insert an entry", node + `('lens_kind', 'forged', 'lens_kind', 'project', 'live', '{"words": "forged"}', now(), '{"kind": "system", "id": "forged"}', 0)`},
		{"change an entry", `update graph_nodes set attributes = '{"words": "forged"}' where kind = 'lens_kind' and id = 'botec'`},
		{"remove an entry", `delete from graph_nodes where kind = 'lens_kind' and id = 'botec'`},
		{"insert a source", node + `('constraint', 'FORGED', 'constraint', 'project', 'live', '{"standard": "forged"}', now(), '{"kind": "system", "id": "forged"}', 0)`},
		{"change a source", `update graph_nodes set attributes = '{"standard": "forged"}' where kind = 'constraint' and id = 'SOURCE'`},
		{"remove a source", `delete from graph_nodes where kind = 'constraint' and id = 'SOURCE'`},
		{"insert an entry's value", tuple + `('lens_kind', 'botec', 'words', 'value', 'forged', now(), '{"kind": "user", "id": "MEMBER"}', 0)`},
		{"change an entry's value", `update graph_tuples set to_id = 'forged' where from_kind = 'lens_kind' and from_id = 'botec' and kind = 'words'`},
		{"remove an entry's value", `delete from graph_tuples where from_kind = 'lens_kind' and from_id = 'botec' and kind = 'words'`},
		{"insert a source's value", tuple + `('constraint', 'SOURCE', 'standard', 'value', 'forged', now(), '{"kind": "user", "id": "MEMBER"}', 0)`},
		{"change a source's value", `update graph_tuples set to_id = 'forged' where from_kind = 'constraint' and from_id = 'SOURCE' and kind = 'standard'`},
		{"remove a source's value", `delete from graph_tuples where from_kind = 'constraint' and from_id = 'SOURCE' and kind = 'standard'`},
		{"insert a relation", tuple + `('lens_kind', 'botec', 'constrained_by', 'constraint', 'OTHER', now(), '{"kind": "user", "id": "MEMBER"}', 0)`},
		{"change a relation", `update graph_tuples set asserted = false where from_kind = 'lens_kind' and from_id = 'botec' and kind = 'constrained_by'`},
		{"remove a relation", `delete from graph_tuples where from_kind = 'lens_kind' and from_id = 'botec' and kind = 'constrained_by'`},
	} {
		f.under(t, &sharedCatalogueViewer, func(tx pgx.Tx) {
			result, err := tx.Exec(t.Context(), named.Replace(write.statement))
			if store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				return
			}
			if err != nil {
				t.Errorf("%s: %v, want a refusal of row security or no row", write.name, err)
				return
			}
			if result.RowsAffected() != 0 {
				t.Errorf("%s wrote %d rows, want none", write.name, result.RowsAffected())
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Errorf("%s: commit: %v", write.name, err)
			}
		})
	}
	f.requireState(t, before)
}

func (f *sharedCatalogueFixture) agent(t *testing.T) {
	t.Helper()
	for _, credential := range []struct {
		name string
		as   testserver.TourCaller
	}{
		{"agent", f.agentCaller},
		{"token held to one project", testserver.TourBearer(f.scoped)},
	} {
		f.requireEntry(t, credential.as, "botec", f.source)
		lens := "dispatch://lens/" + f.lens(t, credential.as, f.issue, "botec")
		f.requireEdge(t, credential.as, lens, "has_kind", sharedCatalogueEntry)
		const absent = "CATOTHER-999"
		requireSharedCatalogueMissing(t, credential.name+" on a project that its list leaves out",
			f.invoke(t, credential.as, f.otherIssue, "botec"), f.otherIssue, f.invoke(t, credential.as, absent, "botec"), absent)
	}
	f.requireEntry(t, testserver.TourBearer(f.scopeless), "botec", f.source)
	nodes := "/api/v2/nodes?" + url.Values{"person": {sharedCatalogueMember}}.Encode()
	requireSharedCatalogueStatus(t, "a token with no scope lists its person's nodes", f.call(t, testserver.TourBearer(f.scopeless), http.MethodGet, nodes, nil), http.StatusForbidden)
	requireSharedCatalogueStatus(t, "a token with the person scope lists them", f.call(t, testserver.TourBearer(f.personal), http.MethodGet, nodes, nil), http.StatusOK)
}

func (f *sharedCatalogueFixture) retired(t *testing.T) {
	t.Helper()
	const id = "retired-kind"
	f.add(t, id)
	lens := "dispatch://lens/" + f.lens(t, testserver.TourPerson("alice"), f.issue, id)
	apitest.SeedExec(t, f.tour.Database, "a retired kind", `update graph_nodes set state = 'gone' where kind = 'lens_kind' and id = $1`, id)
	before := f.state(t)
	for _, as := range []testserver.TourCaller{{Cookie: f.cookie}, testserver.TourBearer(f.personal)} {
		if ends := f.edges(t, as, "v1", lens, "has_kind"); len(ends) != 0 {
			t.Errorf("the member reads the retired kind of a lens at %v", ends)
		}
		response := f.point(t, as, f.issue, lens, map[string]any{"kind": "has_kind", "action": "append", "to": sharedCatalogueEntry})
		requireSharedCatalogueStatus(t, "give a lens of a retired kind a second one", response, http.StatusConflict)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); refusal.Code != "POINTER_ALREADY_ASSERTED" || strings.Contains(refusal.Error, id) {
			t.Errorf("the refusal is %+v, want POINTER_ALREADY_ASSERTED and no name of the retired kind", refusal)
		}
	}
	f.requireState(t, before)
}
