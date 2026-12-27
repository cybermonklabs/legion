package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	storedCountOpen   = "OPEN"
	storedCountHidden = "HUSH"
	// storedCountAuthor asks each run and leaves HUSH later, since a run is shown to the person who asked it alone.
	storedCountAuthor   = "alice@example.com"
	storedCountOutsider = "bob@example.com"
)

// storedCountCase is a target that a source of OPEN and a source of HUSH, both of one kind, point at.
type storedCountCase struct {
	relation, source   string
	targetKind, target string
	// ownRun is a target that nobody but the person who asked the run may see.
	ownRun bool
	// beside is how many sources that everybody sees point at the target too.
	beside int
}

func (c storedCountCase) String() string { return c.source + " " + c.relation + " " + c.targetKind }

// storedCountWriter writes nothing but nodes of kind, so that a count of what they wrote is a count of that kind.
func storedCountWriter(kind string) string {
	return strings.ReplaceAll(kind, "_", "-") + "-writer@example.com"
}

// withinOneProject are the relations whose two ends Dispatch holds to one project, so that a project hides both.
var withinOneProject = map[string]string{
	graphstore.TuplePartOf:      "a node stands under one issue with the node that it stands on",
	graphstore.TupleTriggeredBy: "a lens is triggered by a lens under its own issue",
	graphstore.TuplePreventedBy: "a risk is prevented by a check of its own project",
}

type storedCountWorld struct {
	t        *testing.T
	database *store.Store
	request  *store.Store
	cases    []storedCountCase
	at       time.Time
}

func (w *storedCountWorld) exec(what, statement string, args ...any) {
	w.t.Helper()
	if _, err := w.database.Pool.Exec(w.t.Context(), statement, args...); err != nil {
		w.t.Fatalf("%s: %v", what, err)
	}
}

func (w *storedCountWorld) write(run string, nodes []graphstore.Node, tuples []graphstore.Tuple) {
	w.t.Helper()
	ctx := w.t.Context()
	if run != "" {
		ctx = store.WithRun(ctx, run)
	}
	if err := pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error { return graphstore.Write(ctx, tx, nodes, tuples) }); err != nil {
		w.t.Fatalf("write %d nodes and %d tuples: %v", len(nodes), len(tuples), err)
	}
}

func (w *storedCountWorld) run(project, author string) string {
	w.t.Helper()
	var id string
	if err := w.database.Pool.QueryRow(w.t.Context(), `insert into going_requests (author, project, words, ends_at)
		values (jsonb_build_object('kind', 'user', 'id', $1::text), $2, 'What changed?', now() + interval '1 hour') returning id::text`,
		author, project).Scan(&id); err != nil {
		w.t.Fatalf("ask a run: %v", err)
	}
	if err := pgx.BeginFunc(w.t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		written, err := graphstore.WriteRun(w.t.Context(), tx, id)
		if err == nil && !written.Held {
			err = fmt.Errorf("the record holds no run %s", id)
		}
		return err
	}); err != nil {
		w.t.Fatalf("write the run %s: %v", id, err)
	}
	return id
}

func (w *storedCountWorld) node(kind, id, project, author, run string) graphstore.Node {
	by := model.Actor{Kind: "user", ID: author}
	node := graphstore.Node{
		Kind: StoredKindOf(kind), ID: id, Supertag: StoredKindOf(kind), Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
		Project: project, MadeAt: w.at, MadeBy: by, SourceEvent: graphstore.NoEvent,
	}
	switch kind {
	case graphstore.KindIssue:
		node = graphstore.IssueNode(id, project, by, w.at)
	case graphstore.KindArtifact:
		node = graphstore.ArtifactNode(id, project, "", by, w.at)
	case graphstore.KindAsk:
		node = graphstore.AskNode(id, project, nil, by, w.at)
	case graphstore.KindMessage:
		node = graphstore.MessageNode(id, project, nil, by, w.at)
	case graphstore.KindRisk:
		node.Attributes = graphstore.RiskAttributes{Heading: "A risk"}
	case graphstore.KindConstraint:
		node.Attributes = graphstore.ConstraintAttributes{Standard: "A standard"}
	}
	node.Changed = run != ""
	return node
}

func (w *storedCountWorld) tuple(kind, id, relation, toKind, toID, author string) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: StoredKindOf(kind), FromID: id, Kind: relation, ToKind: toKind, ToID: toID,
		At: w.at, Who: model.Actor{Kind: "user", ID: author}, SourceEvent: graphstore.NoEvent, Asserted: true,
	}
}

func (w *storedCountWorld) lens(project, lensKind, author, run string) string {
	w.t.Helper()
	id := uuid.NewString()
	w.write(run, []graphstore.Node{w.node(graphstore.KindLens, id, project, author, run)}, []graphstore.Tuple{
		w.tuple(graphstore.KindLens, id, graphstore.TuplePartOf, graphstore.KindIssue, project+"-1", author),
		w.tuple(graphstore.KindLens, id, graphstore.TupleHasKind, graphstore.KindLensKind, lensKind, author),
	})
	return id
}

// source writes a node of kind in project, by author and for run where there is one, and answers its address.
func (w *storedCountWorld) source(kind, project, author, run string) string {
	w.t.Helper()
	id, issue := uuid.NewString(), project+"-1"
	var placed []graphstore.Tuple
	switch kind {
	case graphstore.KindIssue:
		id = project + "-2"
		w.exec("create "+id, `insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, $2, 2, 'Changed by a run', '{"kind":"user","id":"carol@example.com"}', 'V')`, id, project)
	case graphstore.KindArtifact, BlockNodeKind:
		var artifact string
		if err := w.database.Pool.QueryRow(w.t.Context(), `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, $2, $3, $3, 'doc', '{"kind":"user","id":"carol@example.com"}') returning id::text, ref_key`,
			issue, project, "document-"+id[:8]).Scan(&artifact, &id); err != nil {
			w.t.Fatalf("create a document of %s: %v", project, err)
		}
		if kind == BlockNodeKind {
			id += "#r1"
			w.exec("create "+id, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				values ($1::uuid, 'r1', $2, 'requirement', 'sha', 'A requirement', 1, now())`, artifact, id)
		}
	case graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage:
		if err := pgx.BeginFunc(w.t.Context(), w.database.Pool, func(tx pgx.Tx) error {
			insertItemWithID(w.t, tx, ItemKind(kind), id, issue)
			return nil
		}); err != nil {
			w.t.Fatal(err)
		}
	case graphstore.KindLens:
		return w.lens(project, graphstore.LensKindPreMortem, author, run)
	case graphstore.KindLensBlock:
		lens := w.lens(project, graphstore.LensKindPreMortem, author, "")
		id = graphstore.FindingID(lens, id)
		placed = []graphstore.Tuple{
			w.tuple(kind, id, graphstore.TuplePartOf, graphstore.KindLens, lens, author),
			w.tuple(kind, id, graphstore.AttributeText, graphstore.KindValue, "A finding.", author),
		}
	case graphstore.KindRisk:
		lens := w.lens(project, graphstore.LensKindPreMortem, author, "")
		placed = []graphstore.Tuple{w.tuple(kind, id, graphstore.TuplePartOf, graphstore.KindLens, lens, author)}
	case graphstore.KindConstraint:
		placed = []graphstore.Tuple{w.tuple(kind, id, graphstore.TuplePartOf, graphstore.KindIssue, issue, author)}
	default:
		w.t.Fatalf("no writer of a %s", kind)
	}
	w.write(run, []graphstore.Node{w.node(kind, id, project, author, run)}, placed)
	return id
}

func newStoredCountWorld(t *testing.T) *storedCountWorld {
	t.Helper()
	database := storetest.Open(t)
	w := &storedCountWorld{t: t, database: database, request: storetest.Request(t, database), at: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)}
	authors := []string{storedCountAuthor}
	for _, kind := range authoredByReasoning.storedFrom {
		authors = append(authors, storedCountWriter(kind))
	}
	w.exec("create the people", `insert into people (email, member_kind) select person, 'full' from unnest($1::text[]) person`,
		append([]string{"carol@example.com", storedCountOutsider}, authors...))
	w.exec("create the projects", `insert into projects (key, name, default_assignee, owner, visibility) values
		('`+storedCountOpen+`', 'Open', 'carol@example.com', 'carol@example.com', 'public'),
		('`+storedCountHidden+`', 'Hidden', 'carol@example.com', 'carol@example.com', 'private')`)
	w.exec("create the issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select key || '-1', key, 1, 'First', '{"kind":"user","id":"carol@example.com"}', 'U' from projects`)
	w.exec("list the authors on HUSH", `insert into project_access (project_key, principal_kind, principal, added_by)
		select $2, 'person', author, '{"kind":"user","id":"carol@example.com"}' from unnest($1::text[]) author`, authors, storedCountHidden)

	both := []string{storedCountOpen, storedCountHidden}
	for _, kind := range changedByRun.storedFrom {
		run := w.run(storedCountOpen, storedCountAuthor)
		for _, project := range both {
			w.source(kind, project, storedCountAuthor, run)
		}
		w.cases = append(w.cases, storedCountCase{relation: changedByRun.kind, source: kind, targetKind: graphstore.KindInteraction, target: run, ownRun: true})
	}
	for _, kind := range authoredByReasoning.storedFrom {
		author := storedCountWriter(kind)
		for _, project := range both {
			if kind == graphstore.KindInteraction {
				w.run(project, author)
				continue
			}
			id := w.source(kind, project, author, "")
			nodes, tuples, _ := graphstore.AuthorFacts(StoredKindOf(kind), id, model.Actor{Kind: "user", ID: author}, w.at, graphstore.NoEvent)
			w.write("", nodes, tuples)
		}
		w.cases = append(w.cases, storedCountCase{relation: authoredByReasoning.kind, source: kind, targetKind: graphstore.KindPerson, target: author, ownRun: kind == graphstore.KindInteraction})
	}

	kind := graphstore.LensKind{ID: "stored-count", Words: "What counts?", Source: "A standard of the catalogue", Reference: "https://example.com/standard"}
	var standard string
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) (err error) {
		standard, err = graphstore.AddLensKind(t.Context(), tx, kind, w.at)
		return err
	}); err != nil {
		t.Fatalf("add a lens kind: %v", err)
	}
	for _, project := range both {
		requirement := w.source(BlockNodeKind, project, storedCountAuthor, "")
		w.write("", nil, []graphstore.Tuple{
			w.tuple(BlockNodeKind, requirement, graphstore.TupleConstrainedBy, graphstore.KindConstraint, standard, storedCountAuthor)})
		w.lens(project, kind.ID, storedCountAuthor, "")
	}
	w.cases = append(w.cases,
		storedCountCase{relation: graphstore.TupleConstrainedBy, source: BlockNodeKind, targetKind: graphstore.KindConstraint, target: standard, beside: 1},
		storedCountCase{relation: graphstore.TupleHasKind, source: graphstore.KindLens, targetKind: graphstore.KindLensKind, target: kind.ID})
	return w
}

func (w *storedCountWorld) count(ctx context.Context, person string, c storedCountCase) int {
	w.t.Helper()
	who := model.Actor{Kind: "user", ID: person, Credential: &model.Credential{Scopes: model.Scopes}}
	viewer, err := access.Resolve(ctx, w.database.Pool, who)
	if err != nil {
		w.t.Fatalf("resolve what %s sees: %v", person, err)
	}
	ctx = store.WithViewer(ctx, store.Viewer{
		Sees: viewer.Sees, EveryProject: viewer.EveryProject, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
	counts, err := BacklinkCounts(ctx, w.request.Pool, who, c.targetKind, []string{c.target}, nil)
	if err != nil {
		w.t.Fatalf("%s counts %s: %v", person, c, err)
	}
	return counts[c.target]
}

// reader is the person who counts the case's target as a member of HUSH, and as an outsider once the list drops them.
func (c storedCountCase) reader() string {
	if c.ownRun && c.targetKind == graphstore.KindPerson {
		return c.target
	}
	return storedCountAuthor
}

func (w *storedCountWorld) require(when string, author, outsider int) {
	w.t.Helper()
	for _, c := range w.cases {
		if got := w.count(w.t.Context(), c.reader(), c); got != author+c.beside {
			w.t.Errorf("%s: %s counts %d of %s, want %d", when, c.reader(), got, c, author+c.beside)
		}
		want := outsider + c.beside
		if c.ownRun {
			want = 0
		}
		if got := w.count(w.t.Context(), storedCountOutsider, c); got != want {
			w.t.Errorf("%s: %s counts %d of %s, want %d", when, storedCountOutsider, got, c, want)
		}
	}
}

func TestABacklinkCountLeavesOutEachHiddenSourceThatTheStoreAloneHolds(t *testing.T) {
	t.Parallel()
	w := newStoredCountWorld(t)

	t.Run("each source kind of the counts has a case", func(t *testing.T) {
		covered := map[string]bool{}
		for _, c := range w.cases {
			covered[c.source+" "+c.relation] = true
		}
		for target, arms := range backlinkArms {
			for _, arm := range arms {
				for _, source := range arm.storedFrom {
					switch _, within := withinOneProject[arm.kind]; {
					case within, covered[source+" "+arm.kind]:
					// The catalogue is the deployment's, so no lens kind is of a project.
					case source == graphstore.KindLensKind:
					default:
						t.Errorf("the count of a %s takes the %s of a %s, and no case hides one", target, arm.kind, source)
					}
				}
			}
		}
	})

	w.require("while HUSH is private", 2, 1)
	w.exec("take the authors off the list of HUSH", `delete from project_access where project_key = $1`, storedCountHidden)
	w.require("after the authors left HUSH", 1, 1)
	w.exec("make HUSH public", `update projects set visibility = 'public' where key = $1`, storedCountHidden)
	w.require("while every project is public", 2, 2)
	w.exec("make HUSH private again", `update projects set visibility = 'private' where key = $1`, storedCountHidden)
	w.require("while HUSH is private again", 1, 1)

	unchecked := WithCountStatement(t.Context(), func(statement, _ string, _ []string, _ bool) string {
		return strings.ReplaceAll(statement, ` and `+liveVisibleNodeOf(`r.from_kind`, `r.from_id`), "")
	})
	var every []string
	for _, c := range w.cases {
		every = append(every, c.String())
	}
	for _, control := range []struct {
		name, change string
		ctx          context.Context
		want         []string
	}{
		{"without the check of the source", `select`, unchecked, nil},
		{"without the check and the policies of graph_nodes", `alter table graph_nodes disable row level security`, unchecked, nil},
		{"without the check and the policies of either table", `alter table graph_tuples disable row level security`, unchecked, every},
		{"without the policies of either table", `select`, t.Context(), nil},
	} {
		w.exec(control.name, control.change)
		var hidden []string
		for _, c := range w.cases {
			switch got := w.count(control.ctx, c.reader(), c) - c.beside; got {
			case 1:
			case 2:
				hidden = append(hidden, c.String())
			default:
				t.Errorf("control, %s: %s counts %d of %s", control.name, c.reader(), got+c.beside, c)
			}
		}
		if !slices.Equal(hidden, control.want) {
			t.Errorf("control, %s: the hidden source counts in %q, want %q", control.name, hidden, control.want)
		}
	}
}
