package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestALinkNamesAPersonToWhoReadsWhatItStartsAt: a limited member reads no other person's node, and still reads who answered
// a question that they see. A relation that PersonLinkKinds does not name stays closed to them.
func TestALinkNamesAPersonToWhoReadsWhatItStartsAt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const (
		writer   = `{"kind":"user","id":"carol"}`
		agents   = "alias_of"
		unlisted = "praised_by"
	)
	if slices.Contains(PersonLinkKinds, unlisted) {
		t.Fatalf("%s is in PersonLinkKinds, and this test needs a relation that is not", unlisted)
	}
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
		('VISA', 'Visible', 'carol', 'public'), ('HIDE', 'Hidden', 'dave', 'private')`)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker) values
		('visible-agent', 'VISA', true), ('hidden-agent', 'HIDE', true), ('unplaced-agent', null, null)`)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, project_key, visibility, state, made_at, made_by, source_event) values
		('ask', 'visible-ask', 'ask', 'VISA', 'project', 'live', now(), $1, 0),
		('ask', 'hidden-ask', 'ask', 'HIDE', 'project', 'live', now(), $1, 0),
		('interaction', 'run-of-carol', 'interaction', null, 'author', 'live', now(), $1, 0),
		('session', 'visible-agent', 'session', null, 'project', 'live', now(), $1, 0),
		('session', 'hidden-agent', 'session', null, 'project', 'live', now(), $1, 0),
		('session', 'unplaced-agent', 'session', null, 'project', 'live', now(), $1, 0),
		('person', 'bob', 'person', null, 'public', 'live', now(), '{"kind":"user","id":"bob"}', 0)`, writer)
	items := slices.DeleteFunc(slices.Clone(PersonLinkKinds), func(relation string) bool { return relation == agents })
	var all, visible, placed []string
	for _, source := range []struct {
		kind, id  string
		relations []string
	}{
		{"ask", "visible-ask", items},
		{"ask", "hidden-ask", items},
		{"interaction", "run-of-carol", items},
		{"session", "visible-agent", []string{agents}},
		{"session", "hidden-agent", []string{agents}},
		{"session", "unplaced-agent", []string{agents}},
	} {
		for _, relation := range append(slices.Clone(source.relations), unlisted) {
			changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ($1, $2, $3, 'person', 'bob', now(), $4, 0)`, source.kind, source.id, relation, writer)
			link := source.id + " " + relation
			all = append(all, link)
			if relation == unlisted {
				continue
			}
			if strings.HasPrefix(source.id, "visible-") {
				visible = append(visible, link)
			}
			if !strings.HasPrefix(source.id, "unplaced-") && source.kind != "interaction" {
				placed = append(placed, link)
			}
		}
	}
	for _, links := range [][]string{all, visible, placed} {
		slices.Sort(links)
	}
	const (
		bobsLinks  = ` from graph_tuples where to_kind = 'person' and to_id = 'bob'`
		linksOfBob = `select from_id || ' ' || kind` + bobsLinks
		// The migrations store the tuples of the catalogue without keys, and the fill below gives them theirs, so those are left out.
		keys = `select from_id || ' ' || kind || ' ' || jsonb_build_array(project_key, owner, parties, target_project_keys, target_owner_required, target_parties,
			copied_project_keys, copied_owner_required, copied_parties)` + bobsLinks
	)
	stamped := readNames(t, database.Pool, keys)
	check := func(when string) {
		t.Helper()
		if got := readNames(t, database.Pool, linksOfBob); !slices.Equal(got, all) {
			t.Fatalf("%s, the table holds the links %q, want %q", when, got, all)
		}
		for _, reader := range []struct {
			name string
			sees []string
			want []string
		}{
			{"a limited member of the visible project", []string{"VISA"}, visible},
			{"a limited member of both projects", []string{"HIDE", "VISA"}, placed},
			{"a limited member of no project", nil, nil},
		} {
			readAsRequest(t, database, Viewer{Person: "rita", Sees: reader.sees}, func(tx pgx.Tx) {
				if got := readNames(t, tx, linksOfBob); !slices.Equal(got, reader.want) {
					t.Errorf("%s, %s reads the links %q, want %q", when, reader.name, got, reader.want)
				}
				if got := readNames(t, tx, `select id from graph_nodes where kind = 'person'`); len(got) != 0 {
					t.Errorf("%s, %s reads the nodes of the people %q, want none", when, reader.name, got)
				}
			})
		}
		if got := readNames(t, database.Pool, keys); !slices.Equal(got, stamped) {
			t.Errorf("%s, the links hold %q, want %q", when, got, stamped)
		}
	}
	check("as stamped")
	changeRow(t, database, `set session_replication_role = replica;
		update graph_tuples set project_key = null, owner = null, parties = null, target_project_keys = null, target_owner_required = null,
			target_parties = null, copied_project_keys = null, copied_owner_required = null, copied_parties = null;
		reset session_replication_role`)
	readAsRequest(t, database, Viewer{Person: "rita", Sees: []string{"HIDE", "VISA"}}, func(tx pgx.Tx) {
		if got := readNames(t, tx, linksOfBob); len(got) != 0 {
			t.Fatalf("before the fill, a limited member reads the links %q, want none", got)
		}
	})
	fillTuples(t, database)
	check("as filled")
}

func readAsRequest(t *testing.T, database *Store, viewer Viewer, read func(pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := SetViewer(t.Context(), tx, viewer); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "set local role dispatch_app"); err != nil {
		t.Fatal(err)
	}
	read(tx)
}
