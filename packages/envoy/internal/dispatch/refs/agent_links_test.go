package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	agentLinkMember   = "alice@example.com"
	agentLinkOutsider = "bob@example.com"
	agentLinkLimited  = "frank@example.com"
)

// agentLinkWorld holds agents of OPEN, whose sessions every reader sees, at work in OPEN with a credential of OPEN and one of the
// private project HUSH.
type agentLinkWorld struct{ storedCountWorld }

// agentLink is what one agent made twice in OPEN: first for OPEN, then for HUSH.
type agentLink struct {
	name, agent string
	kinds       []string
	sources     []string
	// documents hold the sources that are blocks.
	documents []string
}

func newAgentLinkWorld(t *testing.T, agents ...string) *agentLinkWorld {
	t.Helper()
	database := storetest.Open(t)
	w := &agentLinkWorld{storedCountWorld{t: t, database: database, request: storetest.Request(t, database), at: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)}}
	w.exec("create the people", `insert into people (email, member_kind) values
		('carol@example.com', 'full'), ($1, 'full'), ($2, 'full'), ($3, 'restricted')`, agentLinkMember, agentLinkOutsider, agentLinkLimited)
	w.exec("create the projects", `insert into projects (key, name, default_assignee, owner, visibility) values
		($1, 'Open', 'carol@example.com', 'carol@example.com', 'public'), ($2, 'Hidden', 'carol@example.com', 'carol@example.com', 'private')`,
		storedCountOpen, storedCountHidden)
	w.exec("create the issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select key || '-1', key, 1, 'First', '{"kind":"user","id":"carol@example.com"}', 'U' from projects`)
	w.exec("list the members", `insert into project_access (project_key, principal_kind, principal, added_by) values
		($1, 'person', $3, '{"kind":"user","id":"carol@example.com"}'), ($2, 'person', $4, '{"kind":"user","id":"carol@example.com"}')`,
		storedCountHidden, storedCountOpen, agentLinkMember, agentLinkLimited)
	for _, agent := range agents {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			_, err := store.RecordSessionUse(t.Context(), tx, store.SessionUse{Session: agent, Person: agentLinkMember, Project: storedCountOpen, Broker: true})
			return err
		}); err != nil {
			t.Fatalf("record the session %s: %v", agent, err)
		}
	}
	return w
}

func agentAt(agent, project string) model.Actor {
	owner := agentLinkMember
	return model.Actor{Kind: "session", ID: agent, Owner: &owner, Project: &project, Proven: true}
}

func (w *agentLinkWorld) constraint(agent, project string) string {
	w.t.Helper()
	id := w.source(graphstore.KindConstraint, storedCountOpen, "carol@example.com", "")
	nodes, tuples, _ := graphstore.AuthorFacts(graphstore.KindConstraint, id, agentAt(agent, project), w.at, graphstore.NoEvent)
	w.write("", nodes, tuples)
	return id
}

// decision writes a document whose first author is another agent, then drops the decision from it and takes it back.
func (w *agentLinkWorld) decision(agent, project string) (source, document string) {
	w.t.Helper()
	d := parentDocument{database: w.database}
	if err := pgx.BeginFunc(w.t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(w.t.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
			select $1 || '-' || max(number) + 1, $1, max(number) + 1, 'Decided', '{"kind":"user","id":"carol@example.com"}', 'U' || max(number)
			from issues where project_key = $1 returning key`, storedCountOpen).Scan(&d.issue); err != nil {
			return err
		}
		d.artifact, d.refKey = createReferenceArtifact(w.t, tx, d.issue, storedCountOpen, "decided")
		return nil
	}); err != nil {
		w.t.Fatal(err)
	}
	decided := renderTypedVersion(w.t, ":::decision{#d1}\nWe chose REST.\n:::\n")
	for number, version := range []typedVersion{decided, renderTypedVersion(w.t, "Nothing is decided.\n"), decided} {
		record := d.writeVersion(w.t, number+1, version.markdown, agentAt("first-author", storedCountOpen))
		commitIndex(w.t, w.database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
			facts, err := versionFacts(w.t.Context(), tx, d.artifact, number+1, version, writerSources(tx, d.artifact, agentAt(agent, project)))
			if err != nil {
				return graphstore.Uncaused{}, err
			}
			_, _, write, err := IndexBlocks(w.t.Context(), tx, versions.HeadForm, d.artifact, number+1, record.at,
				version.markdown, version.blocks, version.located, version.pointers, text.Origins{}, facts)
			return write, err
		}, record.event)
	}
	return d.address("d1"), d.artifact
}

func (w *agentLinkWorld) links() []agentLink {
	w.t.Helper()
	constraint := agentLink{name: "authored_by of a constraint", agent: "constraint-agent", kinds: []string{graphstore.TupleAuthoredBy}}
	decision := agentLink{name: "decided_by of a decision", agent: "decision-agent", kinds: []string{graphstore.TupleDecidedBy}}
	for _, project := range []string{storedCountOpen, storedCountHidden} {
		constraint.sources = append(constraint.sources, w.constraint(constraint.agent, project))
		source, document := w.decision(decision.agent, project)
		decision.sources, decision.documents = append(decision.sources, source), append(decision.documents, document)
	}
	return []agentLink{constraint, decision}
}

func (w *agentLinkWorld) reading(who model.Actor) (context.Context, model.Actor) {
	w.t.Helper()
	viewer, err := access.Resolve(w.t.Context(), w.database.Pool, who)
	if err != nil {
		w.t.Fatalf("resolve what %s sees: %v", who.ID, err)
	}
	who.Viewer = &viewer
	return store.WithViewer(w.t.Context(), store.Viewer{
		Sees: viewer.Sees, EveryProject: viewer.EveryProject, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	}), who
}

func agentLinkPerson(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login, Credential: &model.Credential{Scopes: model.Scopes}}
}

// setTargets gives the agents' links that where names other targets than their stamp did.
func (w *agentLinkWorld) setTargets(what, where, targets string) {
	w.t.Helper()
	if err := pgx.BeginFunc(w.t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(w.t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		tag, err := tx.Exec(w.t.Context(), `update graph_tuples set target_project_keys = `+targets+` where to_kind = 'session' and `+where, storedCountHidden)
		if err == nil && tag.RowsAffected() == 0 {
			w.t.Errorf("%s: no link is there to change", what)
		}
		return err
	}); err != nil {
		w.t.Fatalf("%s: %v", what, err)
	}
}

func TestALinkNamesAnAgentToWhoSeesTheProjectItWorkedFor(t *testing.T) {
	t.Parallel()
	w := newAgentLinkWorld(t, "constraint-agent", "decision-agent", "first-author")
	links := w.links()
	require := func(when string, seesHidden ...string) {
		t.Helper()
		for _, link := range links {
			self := agentAt(link.agent, storedCountHidden)
			self.Credential = &model.Credential{Scopes: model.Scopes, Session: link.agent, Projects: []string{storedCountHidden}, ProjectScope: storedCountHidden}
			for _, who := range []model.Actor{agentLinkPerson(agentLinkMember), self, agentLinkPerson(agentLinkOutsider), agentLinkPerson(agentLinkLimited)} {
				want := link.sources[:1]
				if who.Kind == "session" || slices.Contains(seesHidden, who.ID) {
					want = link.sources
				}
				read, who := w.reading(who)
				edges, err := Edges(read, w.request.Pool, who, Query{Direction: "in", Kind: graphstore.KindSession, ID: link.agent})
				if err != nil {
					t.Fatal(err)
				}
				var listed []string
				for _, edge := range edges {
					listed = append(listed, edge.Node.ID)
				}
				counts, err := BacklinkCounts(read, w.request.Pool, who, graphstore.KindSession, []string{link.agent}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if slices.Sort(listed); !slices.Equal(listed, slices.Sorted(slices.Values(want))) || counts[link.agent] != len(want) {
					t.Errorf("%s, %s, %s: the agent's references are %q and their count is %d, want %q", when, link.name, who.ID, listed, counts[link.agent], want)
				}
				then, err := graphstore.AsOfIn(read, w.request.Pool, graphstore.KindSession, link.agent, time.Now().Add(time.Hour), link.kinds)
				if err != nil {
					t.Fatal(err)
				}
				if len(then) != len(want) {
					t.Errorf("%s, %s, %s: %d links are read as of now, want %d", when, link.name, who.ID, len(then), len(want))
				}
				for index, document := range link.documents {
					edges, err := Edges(read, w.request.Pool, who, Query{Direction: "out", Kind: graphstore.KindArtifact, ID: document})
					if err != nil {
						t.Fatal(err)
					}
					named := slices.ContainsFunc(edges, func(edge Edge) bool { return edge.Node.ID == link.agent })
					if named != (index < len(want)) {
						t.Errorf("%s, %s, %s: document %d names the agent: %t", when, link.name, who.ID, index+1, named)
					}
				}
			}
		}
	}
	require("while HUSH is private", agentLinkMember)
	w.exec("make HUSH public", `update projects set visibility = 'public' where key = $1`, storedCountHidden)
	require("while everything is public", agentLinkMember, agentLinkOutsider)
	w.exec("make HUSH private again", `update projects set visibility = 'private' where key = $1`, storedCountHidden)
	require("while HUSH is private again", agentLinkMember)
	w.setTargets("control", `asserted`, `array_remove(target_project_keys, $1)`)
	require("control, without the project the agent worked for", agentLinkMember, agentLinkOutsider, agentLinkLimited)
}

func TestAWithdrawnAgentLinkStaysGoneForWhoDoesNotSeeTheProjectOfItsWithdrawal(t *testing.T) {
	t.Parallel()
	const agent = "withdrawing-agent"
	w := newAgentLinkWorld(t, agent)
	id := w.constraint(agent, storedCountOpen)
	withdrawn := w.at.Add(time.Hour)
	w.write("", nil, []graphstore.Tuple{{
		FromKind: graphstore.KindConstraint, FromID: id, Kind: graphstore.TupleAuthoredBy, ToKind: graphstore.KindSession, ToID: agent,
		At: withdrawn, Who: agentAt(agent, storedCountHidden), SourceEvent: graphstore.NoEvent, Asserted: false,
	}})
	authored := []string{graphstore.TupleAuthoredBy}
	require := func(when, login string, wantAfter int) {
		t.Helper()
		read, who := w.reading(agentLinkPerson(login))
		for _, moment := range []struct {
			name string
			at   time.Time
			want int
		}{{"before the withdrawal", withdrawn.Add(-time.Minute), 1}, {"after the withdrawal", withdrawn, wantAfter}} {
			out, err := graphstore.AsOfOut(read, w.request.Pool, graphstore.KindConstraint, id, moment.at, authored)
			if err != nil {
				t.Fatal(err)
			}
			in, err := graphstore.AsOfIn(read, w.request.Pool, graphstore.KindSession, agent, moment.at, authored)
			if err != nil {
				t.Fatal(err)
			}
			if len(out) != moment.want || len(in) != moment.want {
				t.Errorf("%s, %s, as of a time %s: %d links out of the constraint and %d into the agent, want %d", when, login, moment.name, len(out), len(in), moment.want)
			}
		}
		current, err := graphstore.CurrentOut(read, w.request.Pool, graphstore.KindConstraint, id, authored)
		if err != nil {
			t.Fatal(err)
		}
		counts, err := BacklinkCounts(read, w.request.Pool, who, graphstore.KindSession, []string{agent}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(current) != wantAfter || counts[agent] != wantAfter {
			t.Errorf("%s, %s, now: %d links and a count of %d, want %d", when, login, len(current), counts[agent], wantAfter)
		}
	}
	require("as stamped", agentLinkMember, 0)
	require("as stamped", agentLinkOutsider, 0)
	w.setTargets("control", `not asserted`, `coalesce(target_project_keys, '{}') || $1::text`)
	require("control, the project on the withdrawal too", agentLinkMember, 0)
	require("control, the project on the withdrawal too", agentLinkOutsider, 1)
}
