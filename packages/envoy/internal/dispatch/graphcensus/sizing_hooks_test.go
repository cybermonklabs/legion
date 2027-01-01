//go:build testhooks

package graphcensus

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

// The sizing's replay parses each version against the block schema the store's type nodes build,
// as the block index that indexed it did, and not against the file this binary embeds: a type the
// store holds and the file lacks would read as unreadable, and the replay would count none of the
// moves of a version holding one. The store here declares claim, which blocks.json does not, in a
// supertag node as a type migration writes one, and the process holds the embedded schema, as the
// census subcommand does. A document's two versions, both indexed inside the window, hold a claim,
// and version 2 moves a paragraph out of it: the replay reads both and counts that one move.
func TestTheSizingReadsAVersionOfATypeOnlyTheStoreDeclares(t *testing.T) {
	// The installed schema is the process's, and the sizing installs the store's: the hook puts
	// back the one installed before the test once it is over.
	var installed pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &installed); err != nil {
		t.Fatalf("decode the installed block schema: %v", err)
	}
	pmdoctest.UseBlockSchema(t, installed)
	if pmdoc.IsTypedBlock("claim") {
		t.Fatalf("the installed block schema declares claim, so the store would declare nothing the file lacks")
	}
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ($1, 'claim', $1, 'project', 'live',
			jsonb_build_object('block_type', true, 'content', $2::text, 'render', 'host', 'version', $3::int, 'position', 99),
			now(), '{"kind": "system", "id": "graphcensus-sizing-test"}', 0)
	`, schemanodes.KindSupertag, string(pmdoc.BlockContentParagraphs), pmdoc.BuiltSchemaVersion()); err != nil {
		t.Fatalf("declare the typed block claim in the store: %v", err)
	}

	// Each version is stored as the block index takes it, the render of its parse, and each of its
	// blocks' texts as the index sums them, which only a schema declaring claim can give: the test
	// renders them under one and puts the embedded schema back before the census runs.
	declaring, err := json.Marshal(pmdoctest.BlockPointerSchema(pmdoc.BlockAttributes{}))
	if err != nil {
		t.Fatalf("encode a block schema declaring claim: %v", err)
	}
	restore, err := pmdoc.UseManifestForTest(declaring)
	if err != nil {
		t.Fatalf("use a block schema declaring claim: %v", err)
	}
	var rendered []string
	var texts []map[string]string
	for _, markdown := range []string{claimVersion1, claimVersion2} {
		render, _ := renderedBlocks(t, markdown)
		rendered = append(rendered, render)
		texts = append(texts, renderedTexts(t, markdown))
	}
	restore()

	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue CORE-1: %v", err)
	}
	var document string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'claims', 'claims.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&document); err != nil {
		t.Fatalf("create the document: %v", err)
	}
	// The block index records each block a version writes, drops or changes the text of, at that
	// version, and every block of the document's first.
	held := map[string]string{}
	for index, markdown := range rendered {
		number := index + 1
		if _, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')
		`, document, number, markdown); err != nil {
			t.Fatalf("write version %d of the document: %v", number, err)
		}
		written := map[string]*string{}
		for block, text := range texts[index] {
			if earlier, wrote := held[block]; !wrote || earlier != text {
				written[block] = new(text)
			}
		}
		for block := range held {
			if _, kept := texts[index][block]; !kept {
				written[block] = nil
			}
		}
		for _, block := range slices.Sorted(maps.Keys(written)) {
			if _, err := database.Pool.Exec(ctx, `
				insert into document_block_texts (artifact_id, block_id, version, text) values ($1::uuid, $2, $3, $4)
			`, document, block, number, written[block]); err != nil {
				t.Fatalf("record block %s at version %d: %v", block, number, err)
			}
		}
		held = texts[index]
		if _, err := database.Pool.Exec(ctx, `
			insert into document_indexed_versions (artifact_id, version) values ($1::uuid, $2)
		`, document, number); err != nil {
			t.Fatalf("record version %d indexed: %v", number, err)
		}
	}

	printed := sizingCensus(t, database)
	got := sizedTerms(t, printed)[movedParents]
	if want := (sizedTerm{tuples: 2, writes: 1, read: 2}); got != want {
		t.Errorf("the sizing counts %d move(s) over the claim document's %d version(s) read, %d of them unreadable; want versions 1 and 2 read, neither unreadable, and the 1 move version 2 makes of a paragraph out of its claim counted, since the store's type nodes declare claim\n%s",
			got.writes, got.read, got.unreadable, printed)
	}
}

// The sizing counts every tuple the writers append, term by term: rows a day is the sum over the
// terms of writes a day times tuples a write (R4), so a kind it leaves out reads the one-year
// verdict low. The test takes its list of kinds from the writers themselves: it drives every site
// the register of the store's writers lists (writeTheStore), the real site each time, and
// requires each kind of tuple each drive appended to be counted by a term the sizing prints (each
// drive's Counts), naming the drive and the kind where none does. The outbox's record of a batch
// is driven twice, once over the bus's delivery of a comment and once over the receipt of its
// mention, so the delivered_to of a comment event the bus delivers and that of a mention's attempt
// are each held to a term of their own.
//
// The history holds at least one write of every term, so that the sum over the terms sees each:
// a version that drops a block, which the index states gone, moves a paragraph out of a callout,
// which it states as the retraction of one parent and the assertion of the other, and brings the
// dropped block back, beside the blocks each version writes afresh, a reference and the texts
// the blocks child moves; a comment with each fact its write states, its mention's delivery and the
// bus's delivery of it, beside the sent fallback copies an older build left; the read marks that
// comment and a message move, a clear, a dismissal and a snooze; a message with a reply and a
// delivery; the events of an ask; and a row of each further table a term counts
// (seedSizedRelations). Every term is printed with the tuples a write this test states for it and
// its writes inside the window or the writes it is assumed at, none of them zero, and the rows a
// day of graph_tuples is exactly their sum.
func TestTheSizingCountsEveryTupleTheWritersAppend(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	seedSizedHistory(t, database)
	appended, countedBy := writeTheStore(t, database)
	printed := sizingCensus(t, database)
	terms := sizedTerms(t, printed)
	for _, written := range slices.SortedFunc(maps.Keys(appended), compareWritten) {
		counting, stated := countedBy[written]
		if !stated {
			t.Errorf("%s appends %s tuples out of a %s node, and no term of the sizing counts them",
				written.writer, written.kind, written.from)
			continue
		}
		for _, term := range counting {
			if _, printedTerm := terms[term]; !printedTerm {
				t.Errorf("%s appends %s tuples out of a %s node, which term %s counts, and the sizing prints no term %s",
					written.writer, written.kind, written.from, term, term)
			}
		}
	}
	for _, written := range slices.SortedFunc(maps.Keys(countedBy), compareWritten) {
		if appended[written] == 0 {
			t.Errorf("this test says %s appends %s tuples out of a %s node, which term %s counts, and it appended none",
				written.writer, written.kind, written.from, strings.Join(countedBy[written], " and "))
		}
	}
	want := map[string]sizedTerm{
		"comment": {tuples: 3, writes: 1}, "authored_by": {tuples: 1, writes: 1}, "anchored_to": {tuples: 1, writes: 1},
		"owned_by": {tuples: 1, writes: 1}, "author_alias": {tuples: 1, writes: 1},
		// The mention's attempt to ses_sized, the comment.created the bus delivered to the role
		// sizer, and the copies an older build's outbox sent to ses_copy and ses_copy_form.
		"delivery": {tuples: 1, writes: 1}, "bus_delivery": {tuples: 1, writes: 1}, "fallback_delivery": {tuples: 1, writes: 2},
		// Five blocks are new at version 1 and one at version 2; version 2 drops one and rewrites
		// the callout, and version 3 brings the dropped one back, so eight rows of the window hold
		// a text.
		"block": {tuples: 3, writes: 6}, "block_restored": {tuples: 4, writes: 1}, "block_gone": {tuples: 1, writes: 1},
		// Version 1 is the document's first indexed version, so it is compared with nothing,
		// version 2 moved one paragraph out of the callout, and version 3 moved none.
		movedParents: {tuples: 2, writes: 1, read: 3},
		"block_ref":  {tuples: 2, writes: 1}, "block_text": {tuples: 2, writes: 8},
		// The comment is alice's first, the delivery records ses_sized and the sent copies
		// ses_copy and ses_copy_form, and the message.created event is the first to address the
		// role sizer, which takes a page with it.
		"person": {tuples: 2, writes: 1}, "session": {tuples: 5, writes: 3}, "role": {tuples: 2, writes: 1},
		"page": {tuples: 3, writes: 1},
		// The comment and the message each move alice's read_through on their thread (migrations
		// 0095 and 0097's triggers), so she takes part in two threads and each is a read mark; the
		// reply, a session's, reaches her in the message's thread, and the ask opened reaches the
		// person it waits on.
		"message_delivery": {tuples: 1, writes: 1}, "read_mark": {tuples: 1, writes: 2}, "clear": {tuples: 1, writes: 1},
		"dismissal": {tuples: 1, writes: 1}, "snooze": {tuples: 1, writes: 1},
		"message": {tuples: 3, writes: 2}, "message_relation": {tuples: 2, writes: 2}, "message_pointer": {tuples: 1, writes: 1},
		"reply": {tuples: 2, writes: 1},
		// The mention is one tuple to its target.
		"mention": {tuples: 1, writes: 1}, "participation": {tuples: 1, writes: 2}, "person_delivery": {tuples: 1, writes: 2},
		"ask_asked_of": {tuples: 4, writes: 1}, "body_block": {tuples: 3, writes: 2}, "body_block_gone": {tuples: 1, writes: 1},
		// The attempts are the mention's and the message's.
		"body_block_ref": {tuples: 2, writes: 1}, "delivery_attempt": {tuples: 14, writes: 2},
		// CORE-2 is a child of CORE-1 and waits on it. The archive was written before the window.
		"issue": {tuples: 3, writes: 2}, "issue_relation": {tuples: 1, writes: 2}, "artifact": {tuples: 3, writes: 1},
		"artifact_part_of": {tuples: 1, writes: 1},
		// The scratch document removed in the window.
		"artifact_removed": {tuples: 1, writes: 1},
		"document_version": {tuples: 2, writes: 3}, "criterion": {tuples: 1, writes: 5 * sizingWindowDays, assumed: true},
		"result": {tuples: 16, writes: 1}, "result_screenshot": {tuples: 1, writes: 2}, "result_retraction": {tuples: 1, writes: 1},
		// The leaf's part_of the root and its depends_on it, and CORE-1's affects of the root.
		"component": {tuples: 2, writes: 2}, "component_relation": {tuples: 1, writes: 3},
		// The ask's part_of the document holding its block beside its anchored_to, an answer's
		// decided_by beside its answered_by and its answer_act, and a resolution's value and its
		// retraction.
		"ask": {tuples: 3, writes: 1}, "ask_opened": {tuples: 7, writes: 1}, "ask_edit": {tuples: 2, writes: 1}, "answer": {tuples: 7, writes: 1},
		"ask_resolved": {tuples: 3, writes: 1}, "ask_follower": {tuples: 1, writes: 1}, "keep": {tuples: 2, writes: 1},
		// The copy of the source document's ask block, the spec's block the settlement flagged, and
		// the version that took out the answered ask's block; no table dates a moved_to.
		"ask_copy": {tuples: 1, writes: 1}, "ask_invalid": {tuples: 2, writes: 1},
		"ask_removal": {tuples: 2, writes: 1}, "block_move": {tuples: 1, writes: 1 * sizingWindowDays, assumed: true},
		"decision": {tuples: 5, writes: 10 * sizingWindowDays, assumed: true},
		"reading":  {tuples: 1, writes: 10 * sizingWindowDays, assumed: true},
		// No table holds a kind of the lenses child's yet, so each term reads the writes it
		// is assumed at, and the tuples its writer appends (storeKinds names each writer).
		"interaction":   {tuples: 11, writes: 10 * sizingWindowDays, assumed: true},
		"frame":         {tuples: 1, writes: 500 * sizingWindowDays, assumed: true},
		"lens":          {tuples: 11, writes: 2 * sizingWindowDays, assumed: true},
		"document_move": {tuples: 1, writes: 1 * sizingWindowDays, assumed: true},
		"lens_finding":  {tuples: 8, writes: 10 * sizingWindowDays, assumed: true},
		"lens_kind":     {tuples: 8, writes: 22, assumed: true},
		"constraint":    {tuples: 11, writes: 1 * sizingWindowDays, assumed: true},
		"risk":          {tuples: 11, writes: 11 * sizingWindowDays, assumed: true},

		"command_bar_run": {tuples: 7, writes: 10 * sizingWindowDays, assumed: true},
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		got, printedTerm := terms[name]
		switch {
		case !printedTerm:
			t.Errorf("the sizing prints no term %s, whose writer appends %d tuple(s) a write", name, want[name].tuples)
		case got != want[name]:
			t.Errorf("the sizing prints term %s as %+v, want %+v", name, got, want[name])
		}
	}
	// A term with no write adds nothing to the sum, so the sum below would read the same with the
	// term left out of it: every term needs a write for that check to see it.
	for _, name := range slices.Sorted(maps.Keys(terms)) {
		if terms[name].writes == 0 {
			t.Errorf("the seeded history gives term %s no write, so the sum of the terms cannot tell whether it counts %s", name, name)
		}
	}
	var tuples int64
	for name, term := range terms {
		if _, wanted := want[name]; !wanted {
			t.Errorf("the sizing prints term %s, which this test does not know", name)
		}
		tuples += term.writes * term.tuples
	}
	var runTuples int64
	for written, count := range appended {
		if slices.Contains(countedBy[written], "command_bar_run") {
			runTuples += count
		}
	}
	if budget := terms["command_bar_run"].tuples; runTuples != budget {
		t.Errorf("command-bar run creation and expiry append %d interaction tuples, sizing counts %d", runTuples, budget)
	}
	match := tuplesADayLine.FindStringSubmatch(printed)
	if wantADay := fmt.Sprintf("%.2f", float64(tuples)/sizingWindowDays); match == nil || match[1] != wantADay {
		t.Errorf("the sizing projects graph_tuples at %v rows a day, want %s: the sum of every term's writes times its tuples, %d, over %d days\n%s",
			match, wantADay, tuples, sizingWindowDays, printed)
	}
}
