package store

import (
	"slices"
	"testing"
)

// TestAStoredDecisionLinkTakesTheEntryOfTheAgentThatDecided: another actor signed the stored links, so their stamp cannot know
// the project that the agent worked for. A link gets its keys from the fill afterwards, or from the stamp where it holds keys
// already, and both give it the same ones, so a link may be signed before its fill or after it. A decision made after the
// stamp is signed by its agent and needs no repair.
func TestAStoredDecisionLinkTakesTheEntryOfTheAgentThatDecided(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	repair := func() { changeRow(t, database, decisionLinkSigners.statement, "(0,0)", "(4294967295,0)") }
	const (
		person  = `{"kind":"user","id":"carol"}`
		server  = `{"kind":"system","id":"dispatch-decisions-step"}`
		first   = `{"kind":"session","id":"first-author","project":"VISA"}`
		hidden  = `{"kind":"session","id":"worker","project":"HIDE"}`
		visible = `{"kind":"session","id":"worker","project":"VISA"}`
		unnamed = `{"kind":"session","id":"worker"}`
	)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
		('VISA', 'Visible', 'carol', 'public'), ('HIDE', 'Hidden', 'dave', 'private')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('VISA-1', 'VISA', 1, 'Visible', 'U', $1)`, person)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ('worker', 'VISA', true, '{}')`)
	document := func(slug string, authors []string) {
		changeRow(t, database, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values ('VISA-1', 'VISA', $1, $1 || '.md', 'doc', $2)`, slug, person)
		for index, author := range authors {
			changeRow(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
				select id, $2, 'We chose REST.', $3, now() + make_interval(mins => $2) from artifacts where slug = $1`, slug, index+1, author)
		}
	}
	holds := func(slug string, version int) {
		changeRow(t, database, `insert into document_block_texts (artifact_id, block_id, version, text) select id, 'd1', $2, 'We chose REST.' from artifacts where slug = $1`, slug, version)
	}
	var all, outside, repaired []string
	for index, decision := range []struct {
		slug, signer string
		// authors are the versions' authors, and held is the first version that holds the decision.
		authors          []string
		held             int
		movedFrom        []string
		withdrawn        bool
		repaired, hidden bool
	}{
		{slug: "moved-from-hidden-work", signer: server, authors: []string{`[` + server + `]`}, held: 1, movedFrom: []string{`[` + hidden + `]`}, repaired: true, hidden: true},
		{slug: "moved-from-visible-work", signer: server, authors: []string{`[` + server + `]`}, held: 1, movedFrom: []string{`[` + visible + `]`}, repaired: true},
		{slug: "moved-from-work-of-no-project", signer: server, authors: []string{`[` + server + `]`}, held: 1, movedFrom: []string{`[` + unnamed + `]`}},
		{slug: "beside-the-first-author", signer: first, authors: []string{`[` + first + `]`, `[` + first + `,` + hidden + `]`}, held: 2, repaired: true, hidden: true},
		{slug: "decided-before-the-hidden-work", signer: first, authors: []string{`[` + first + `,` + visible + `]`, `[` + hidden + `]`}, held: 1, repaired: true},
		{slug: "decided-after-the-hidden-work", signer: first, authors: []string{`[` + hidden + `]`, `[` + first + `,` + visible + `]`}, held: 2, repaired: true},
		{slug: "in-no-version", signer: first, authors: []string{`[` + first + `]`}, held: 1},
		{slug: "withdrawn", signer: first, authors: []string{`[` + first + `,` + hidden + `]`}, held: 1, withdrawn: true},
		{slug: "signed-by-its-agent", signer: hidden, authors: []string{`[` + visible + `]`}, held: 1, hidden: true},
	} {
		all = append(all, decision.slug)
		if !decision.hidden {
			outside = append(outside, decision.slug)
		}
		if decision.repaired {
			repaired = append(repaired, decision.slug)
		}
		document(decision.slug, decision.authors)
		holds(decision.slug, decision.held)
		address := "VISA-1/" + decision.slug + "#d1"
		changeRow(t, database, `insert into graph_nodes (kind, id, supertag, project_key, visibility, state, made_at, made_by, source_event)
			values ('block', $1, 'decision', 'VISA', 'project', 'live', now(), $2, 0)`, address, person)
		if decision.movedFrom != nil {
			old := "old-" + decision.slug
			document(old, decision.movedFrom)
			holds(old, 1)
			changeRow(t, database, `insert into graph_nodes (kind, id, supertag, project_key, visibility, state, made_at, made_by, source_event)
				values ('block', $1, 'decision', 'VISA', 'project', 'gone', now(), $2, 0)`, "VISA-1/"+old+"#d1", person)
			changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('block', $1, 'moved_to', 'block', $2, now(), $3, $4)`, "VISA-1/"+old+"#d1", address, server, index+1)
		}
		changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', $1, 'decided_by', 'session', 'worker', now(), $2, $3, $4)`, address, decision.signer, index+1, !decision.withdrawn)
	}
	for _, names := range [][]string{all, outside, repaired} {
		slices.Sort(names)
	}
	const links = `select split_part(split_part(from_id, '#', 1), '/', 2) from graph_tuples where kind = 'decided_by'`
	reads := func(when string, outsider []string) {
		t.Helper()
		for projects, want := range map[string][]string{"VISA": outsider, "HIDE,VISA": all} {
			for _, open := range []bool{true, false} {
				tx := graphRelationshipViewerOpen(t, database, projects, open)
				if got := readNames(t, tx, links); !slices.Equal(got, want) {
					t.Errorf("%s, a reader of %s (full member %t) reads the links of %q, want %q", when, projects, open, got, want)
				}
				if err := tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	unkey := func() {
		changeRow(t, database, `set session_replication_role = replica;
			update graph_tuples set project_key = null, owner = null, parties = null, target_project_keys = null, target_owner_required = null,
				target_parties = null, copied_project_keys = null, copied_owner_required = null, copied_parties = null;
			reset session_replication_role`)
	}
	unkey()
	fillTuples(t, database)
	reads("control, filled without the repair", slices.DeleteFunc(slices.Clone(all), func(slug string) bool { return slug == "signed-by-its-agent" }))

	const keys = `select (to_jsonb(t) - 'who')::text from graph_tuples t`
	unrepaired := readNames(t, database.Pool, keys)
	changeRow(t, database, `create table signed_before as select seq, who from graph_tuples`)
	repair()
	filledFirst := readNames(t, database.Pool, keys)
	if slices.Equal(filledFirst, unrepaired) {
		t.Errorf("control: the repair changes no key of a filled link, so its order with the fill proves nothing")
	}
	changeRow(t, database, `update graph_tuples link set who = before.who from signed_before before where before.seq = link.seq and link.who is distinct from before.who`)
	if got := readNames(t, database.Pool, keys); !slices.Equal(got, unrepaired) {
		t.Errorf("signed as before, the links hold the keys %q, want %q", got, unrepaired)
	}

	const everything = `select to_jsonb(e)::text from graph_edges e`
	changeRow(t, database, `update projects set visibility = 'public'`)
	edges := readNames(t, graphRelationshipViewerOpen(t, database, "HIDE,VISA", true), everything)
	signers := readNames(t, database.Pool, links+` and who ->> 'id' = to_id`)
	unkey()
	repair()
	if got, want := readNames(t, database.Pool, links+` and who ->> 'id' = to_id`), slices.Sorted(slices.Values(append(slices.Clone(repaired), signers...))); !slices.Equal(got, want) {
		t.Errorf("the agent signs the links of %q, want %q", got, want)
	}
	fillTuples(t, database)
	if repairedFirst := readNames(t, database.Pool, keys); !slices.Equal(repairedFirst, filledFirst) {
		t.Errorf("repaired first and filled then, the links hold the keys %q, want those of the other order: %q", repairedFirst, filledFirst)
	}
	if got := readNames(t, graphRelationshipViewerOpen(t, database, "HIDE,VISA", true), everything); !slices.Equal(got, edges) {
		t.Errorf("with everything public the edges are %q, want what they were before the repair: %q", got, edges)
	}
	changeRow(t, database, `update projects set visibility = 'private' where key = 'HIDE'`)
	reads("repaired", outside)

	changeRow(t, database, `update graph_tuples set who = $1 where kind = 'decided_by' and asserted and split_part(split_part(from_id, '#', 1), '/', 2) = any($2)`, first, repaired)
	reads("control, signed by another while they hold keys", slices.DeleteFunc(slices.Clone(all), func(slug string) bool { return slug == "signed-by-its-agent" }))
	repair()
	reads("repaired while they hold keys", outside)

	for _, made := range []struct{ slug, signer string }{{"made-later-for-hidden-work", hidden}, {"made-later-for-visible-work", visible}} {
		changeRow(t, database, `insert into graph_nodes (kind, id, supertag, project_key, visibility, state, made_at, made_by, source_event)
			values ('block', $1, 'decision', 'VISA', 'project', 'live', now(), $2, 0)`, "VISA-1/"+made.slug+"#d1", person)
		changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('block', $1, 'decided_by', 'session', 'worker', now(), $2, 1)`, "VISA-1/"+made.slug+"#d1", made.signer)
		all = append(all, made.slug)
	}
	outside = append(outside, "made-later-for-visible-work")
	slices.Sort(all)
	slices.Sort(outside)
	reads("with decisions made after the stamp", outside)

	const stored = `select to_jsonb(t)::text from graph_tuples t`
	once := readNames(t, database.Pool, stored)
	repair()
	if got := readNames(t, database.Pool, stored); !slices.Equal(got, once) {
		t.Errorf("a second run changes the links to %q, want %q", got, once)
	}
}

// TestAStepAddedLaterRunsAfterTheKeyFillHasEnded: the release before ended the fill without the step of the signers. Until
// this release has run it, the fill counts as unfinished, and nothing may turn private.
func TestAStepAddedLaterRunsAfterTheKeyFillHasEnded(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ended := func(want bool, when string) {
		t.Helper()
		if done, err := database.KeyFillsDone(t.Context()); err != nil || done != want {
			t.Errorf("%s KeyFillsDone answers %t (%v), want %t", when, done, err, want)
		}
	}
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	ended(true, "control: after a whole fill")
	changeRow(t, database, `delete from key_fills where table_name = $1`, decisionLinkSigners.progress)
	seedContentProjects(t, database)
	seedContentCatalog(t, database, []string{"graph_nodes", "graph_tuples", "artifact_versions", "document_block_texts"})
	const address, agent = "KEYCASE-1/decided#d1", "agent-that-decided"
	changeRow(t, database, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values ('KEYCASE-1', 'SEEDA', 'decided', 'decided.md', 'doc', '{"kind":"user","id":"carol"}')`)
	changeRow(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, 1, 'We chose REST.', jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $1::text, 'project', 'SEEDA')) from artifacts where slug = 'decided'`, agent)
	changeRow(t, database, `insert into document_block_texts (artifact_id, block_id, version, text) select id, 'd1', 1, 'We chose REST.' from artifacts where slug = 'decided'`)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, project_key, visibility, state, made_at, made_by, source_event)
		values ('block', $1, 'decision', 'SEEDA', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`, address)
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('block', $1, 'decided_by', 'session', $2, now(), '{"kind":"system","id":"dispatch-decisions-step"}', 1)`, address, agent)
	ended(false, "with a step that never ran")

	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	ended(true, "after the next fill")
	if signer := readNames(t, database.Pool, `select who ->> 'id' from graph_tuples where kind = 'decided_by' and from_id = `+QuoteLiteral(address)); !slices.Equal(signer, []string{agent}) {
		t.Errorf("the link is signed by %q, want the agent that decided", signer)
	}
}
