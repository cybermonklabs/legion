package comparison

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var tableKeys = map[string]Table{
	"comments":         {Key: []string{"id"}},
	"issue_followers":  {Key: []string{"issue_key", "session"}},
	"issues":           {Key: []string{"key"}},
	"events":           {Key: []string{"id"}, Serial: map[string]string{"id": "events.id"}},
	"issue_last_event": {Key: []string{"issue_key"}, Serial: map[string]string{"event_id": "events.id"}},
}

func row(fields ...any) map[string]any {
	values := map[string]any{}
	for k := 0; k < len(fields); k += 2 {
		values[fields[k].(string)] = fields[k+1]
	}
	return values
}

func TestAColumnAWriteStoresAnotherValueInIsNamedByTableAndColumn(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := stored(run, 0, tableKeys,
		[]Change{{Table: "comments", Op: "INSERT", New: row("id", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "body", "hello", "author", "alice")}},
		[]Change{{Table: "comments", Op: "INSERT", New: row("id", "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902", "body", "hello", "author", "bob")}})
	want := []Difference{{Request: 0, Where: "table comments column author", Row: "id=5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", Base: `"alice"`, Head: `"bob"`}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestTheSlotsAWriteTakesAreComparedByTheirNumberAlone(t *testing.T) {
	t.Parallel()
	const table = "search_upkeep_window_slots"
	shapes := map[string]Table{table: {Name: table, Key: []string{"slot"}}}
	take := func(slot, before float64) Change {
		return Change{Table: table, Op: "UPDATE", Old: row("slot", slot, "touched", before), New: row("slot", slot, "touched", before+1)}
	}
	first := func(slot float64) Change {
		return Change{Table: table, Op: "INSERT", New: row("slot", slot, "touched", 1.0)}
	}
	gone := func(slot float64) Change {
		return Change{Table: table, Op: "DELETE", Old: row("slot", slot, "touched", 1.0)}
	}
	raised := func(slot, before, after float64) Change {
		return Change{Table: table, Op: "UPDATE", Old: row("slot", slot, "touched", before), New: row("slot", slot, "touched", after)}
	}
	for _, tc := range []struct {
		name       string
		base, head []Change
		want       int
	}{
		{"one slot each, another number", []Change{take(28316, 0)}, []Change{take(11643, 0)}, 0},
		{"the same slot, taken once more before on the head", []Change{take(3357, 0)}, []Change{take(3357, 1)}, 0},
		{"a slot that the head is the first to take", []Change{take(28316, 0)}, []Change{first(11643)}, 0},
		{"a slot that the head deletes", []Change{take(28316, 0)}, []Change{gone(28316)}, 2},
		{"a slot that both delete", []Change{gone(28316)}, []Change{gone(28316)}, 0},
		{"a slot the head does not take", []Change{take(28316, 0), take(40, 0)}, []Change{take(11643, 0)}, 1},
		{"a slot the head alone takes", nil, []Change{take(11643, 0)}, 1},
		{"one slot taken twice on the base and two on the head", []Change{take(28316, 0), take(28316, 1)}, []Change{take(11643, 4), take(40, 0)}, 0},
		{"a slot that the head counts twice", []Change{take(28316, 0)}, []Change{raised(11643, 5, 7)}, 1},
		{"a new slot that the head counts twice", []Change{first(28316)}, []Change{{Table: table, Op: "INSERT", New: row("slot", 11643.0, "touched", 2.0)}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stored(onePlainRequest(), 0, shapes, tc.base, tc.head); len(got) != tc.want {
				t.Fatalf("got %+v, want %d differences", got, tc.want)
			}
		})
	}
}

func TestAnInsertTheHeadLeavesOutIsNamedByTable(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := stored(run, 0, tableKeys,
		[]Change{
			{Table: "issue_followers", Op: "INSERT", New: row("issue_key", "ACME-1", "session", "ses_a")},
			{Table: "issue_followers", Op: "INSERT", New: row("issue_key", "ACME-1", "session", "ses_b")},
		},
		[]Change{{Table: "issue_followers", Op: "INSERT", New: row("issue_key", "ACME-1", "session", "ses_a")}})
	want := []Difference{
		{Request: 0, Where: "table issue_followers", Base: "inserted", Head: Absent, Row: "issue_key=ACME-1 session=ses_b"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestRowsPairWhateverOrderEachSideWroteThemIn(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := stored(run, 0, tableKeys,
		[]Change{
			{Table: "comments", Op: "INSERT", New: row("id", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "body", "first")},
			{Table: "comments", Op: "INSERT", New: row("id", "c3f1a2b4-5d6e-4f70-8a9b-0c1d2e3f4a5b", "body", "second")},
		},
		[]Change{
			{Table: "comments", Op: "INSERT", New: row("id", "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902", "body", "second")},
			{Table: "comments", Op: "INSERT", New: row("id", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "body", "first")},
		})
	if len(got) != 0 {
		t.Fatalf("got %+v, want no difference", got)
	}
	if paired := run.ids["5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01"]; paired != "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d" {
		t.Fatalf("the base's first comment is paired with %q, want the head's comment of the same body", paired)
	}
}

// Each side writes a document's two blocks, and a pending backlink naming each block, in the order
// of its random block ids. The backlinks, alike but for those ids, sort first; the blocks differ in
// their position and type, which pair them and teach the ids that pair the backlinks.
func TestRowsAlikeButForIDsPairOnceAnotherTableTeachesTheirIDs(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	const heading, paragraph = "11b62dac-039d-4140-b0f0-7d8f0729c4c8", "9cd44c6f-1b00-4630-a138-d1ccf716880a"
	const headHeading, headParagraph = "6c123686-4aae-4ba9-af6a-c4e8465e3a5f", "390d9ccc-31cf-42e2-99e9-0051eda78a87"
	shapes := map[string]Table{
		"backlink_pending": {Key: []string{"id"}, Serial: map[string]string{"id": "backlink_pending.id"}},
		"document_blocks":  {Key: []string{"block_id"}},
	}
	got := stored(run, 0, shapes,
		[]Change{
			{Table: "backlink_pending", Op: "INSERT", New: row("id", float64(75), "key", "TOUR1-1/spec#"+heading)},
			{Table: "backlink_pending", Op: "INSERT", New: row("id", float64(76), "key", "TOUR1-1/spec#"+paragraph)},
			{Table: "document_blocks", Op: "INSERT", New: row("block_id", heading, "position", float64(0), "type", "heading")},
			{Table: "document_blocks", Op: "INSERT", New: row("block_id", paragraph, "position", float64(1), "type", "paragraph")},
		},
		[]Change{
			{Table: "backlink_pending", Op: "INSERT", New: row("id", float64(75), "key", "TOUR1-1/spec#"+headParagraph)},
			{Table: "backlink_pending", Op: "INSERT", New: row("id", float64(76), "key", "TOUR1-1/spec#"+headHeading)},
			{Table: "document_blocks", Op: "INSERT", New: row("block_id", headParagraph, "position", float64(1), "type", "paragraph")},
			{Table: "document_blocks", Op: "INSERT", New: row("block_id", headHeading, "position", float64(0), "type", "heading")},
		})
	if len(got) != 0 {
		t.Fatalf("got %+v, want no difference", got)
	}
	if paired := run.ids[heading]; paired != headHeading {
		t.Fatalf("the base's heading block is paired with %q, want the head's heading block", paired)
	}
}

func TestASegmentedColumnComparesAllButItsTimesAndTransactionIDs(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	inputs := func(at time.Time, transaction, title string) string {
		return fmt.Sprintf("%d.%06d:ACME-1:%s:-:-:dd445a86:%s", at.Unix(), at.Nanosecond()/1000, transaction, title)
	}
	shapes := map[string]Table{"search_coverage_issues": {Name: "search_coverage_issues", Key: []string{"key"}}}
	same := stored(run, 0, shapes,
		[]Change{{Table: "search_coverage_issues", Op: "INSERT", New: row("key", "ACME-1", "inputs", inputs(runStart.Add(500*time.Millisecond), "8889", "A toured: issue"))}},
		[]Change{{Table: "search_coverage_issues", Op: "INSERT", New: row("key", "ACME-1", "inputs", inputs(runStart.Add(2500*time.Millisecond), "8895", "A toured: issue"))}})
	if len(same) != 0 {
		t.Fatalf("got %+v, want no difference: the time lies in request 0 on each side, and the transaction ids are left out", same)
	}
	other := stored(run, 0, shapes,
		[]Change{{Table: "search_coverage_issues", Op: "INSERT", New: row("key", "ACME-1", "inputs", inputs(runStart.Add(500*time.Millisecond), "8889", "A toured: issue"))}},
		[]Change{{Table: "search_coverage_issues", Op: "INSERT", New: row("key", "ACME-1", "inputs", inputs(runStart.Add(2500*time.Millisecond), "8895", "A toured issue"))}})
	if len(other) != 1 || !strings.HasPrefix(other[0].Where, "table search_coverage_issues column inputs") {
		t.Fatalf("got %+v, want the inputs, whose title differs", other)
	}
}

func TestAnUpdateIsComparedOnTheColumnsEitherSideChanged(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	same := stored(run, 0, tableKeys,
		[]Change{{Table: "issues", Op: "UPDATE",
			Old: row("key", "ACME-1", "status", "open", "touched", "2026-12-26T09:00:00+00:00"),
			New: row("key", "ACME-1", "status", "closed", "touched", "2026-12-27T10:00:00.5+00:00")}},
		[]Change{{Table: "issues", Op: "UPDATE",
			Old: row("key", "ACME-1", "status", "open", "touched", "2026-12-26T09:00:00+00:00"),
			New: row("key", "ACME-1", "status", "closed", "touched", "2026-12-27T10:00:02.5+00:00")}})
	if len(same) != 0 {
		t.Fatalf("the same update: got %+v, want no difference", same)
	}
	got := stored(run, 0, tableKeys,
		[]Change{{Table: "issues", Op: "UPDATE", Old: row("key", "ACME-2", "status", "open", "title", "x"), New: row("key", "ACME-2", "status", "closed", "title", "x")}},
		[]Change{{Table: "issues", Op: "UPDATE", Old: row("key", "ACME-2", "status", "open", "title", "x"), New: row("key", "ACME-2", "status", "open", "title", "y")}})
	want := []Difference{
		{Request: 0, Where: "table issues column status", Row: "key=ACME-2", Base: `"closed"`, Head: `"open"`},
		{Request: 0, Where: "table issues column title", Row: "key=ACME-2", Base: `"x"`, Head: `"y"`},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("an update that sets another column: got %+v, want %+v", got, want)
	}
}

func event(id int, owner, key string, seq int, kind, payload string) Change {
	values := row("id", id, "seq", seq, "type", kind, "payload", payload, "issue_key", nil, "artifact_id", nil, "project_key", nil)
	values[owner] = key
	return Change{Table: "events", Op: "INSERT", New: values}
}

func TestAnEventTheHeadDropsIsNamedByItsTypeNumberAndOwner(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := stored(run, 0, tableKeys,
		[]Change{
			event(41, "issue_key", "ACME-1", 4, "comment.created", `{"body":"hello"}`),
			event(42, "issue_key", "ACME-1", 5, "issue.updated", `{"title":"x"}`),
		},
		[]Change{event(41, "issue_key", "ACME-1", 4, "comment.created", `{"body":"hello"}`)})
	want := []Difference{{Request: 0, Where: "event issue.updated #5 of issue ACME-1", Base: "written", Head: Absent}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAnEventsChangedPayloadIsNamedByTheEventAndColumn(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := stored(run, 0, tableKeys,
		[]Change{event(41, "artifact_id", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", 2, "artifact.updated", `{"version":3}`)},
		[]Change{event(41, "artifact_id", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", 2, "artifact.updated", `{"version":4}`)})
	want := []Difference{{Request: 0, Where: "event artifact.updated #2 of document 5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01 column payload",
		Base: `"{\"version\":3}"`, Head: `"{\"version\":4}"`}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAnEventNumberedOtherwiseIsNamed(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := stored(run, 0, tableKeys,
		[]Change{event(41, "project_key", "ACME", 7, "project.updated", `{}`)},
		[]Change{event(41, "project_key", "ACME", 8, "project.updated", `{}`)})
	want := []Difference{
		{Request: 0, Where: "event project.updated #7 of project ACME", Base: "written", Head: Absent},
		{Request: 0, Where: "event project.updated #8 of project ACME", Base: Absent, Head: "written"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// Each owner numbers its own events, so the numbers of two events that one transaction wrote for two
// owners say nothing of which came first. Their ids do, and a reader of the feed gets them in that
// order, whether one transaction wrote them or two.
func TestTwoEventsWrittenInTheOtherOrderAreNamed(t *testing.T) {
	t.Parallel()
	wrote := func(removedIn, addedIn string, removed, added int) []Change {
		events := []Change{event(removed, "issue_key", "ACME-1", 4, "issue.child_removed", `{}`), event(added, "issue_key", "ACME-2", 7, "issue.child_added", `{}`)}
		events[0].Xact, events[1].Xact = removedIn, addedIn
		return events
	}
	got := stored(onePlainRequest(), 0, tableKeys, wrote("700", "700", 41, 42), wrote("900", "900", 52, 51))
	want := []Difference{{Request: 0, Where: "event issue.child_added #7 of issue ACME-2 column id",
		Base: "after issue.child_removed #4 of issue ACME-1", Head: "before issue.child_removed #4 of issue ACME-1"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if shifted := stored(onePlainRequest(), 0, tableKeys, wrote("700", "700", 41, 42), wrote("900", "900", 51, 52)); len(shifted) != 0 {
		t.Fatalf("the same order under later ids: got %+v, want no difference", shifted)
	}
	apart := stored(onePlainRequest(), 0, tableKeys, wrote("700", "701", 41, 42), wrote("901", "900", 52, 51))
	want[0].Base, want[0].Head = want[0].Base+", of another transaction", want[0].Head+", of another transaction"
	if !slices.Equal(apart, want) {
		t.Fatalf("two transactions that wrote them in the other order: got %+v, want %+v", apart, want)
	}
}

// graph_tuples numbers its rows as it takes them, and that number matches through the map too, so the order
// one transaction wrote two rows in is held as an event's is.
func TestTwoRowsATransactionWroteInTheOtherOrderAreNamed(t *testing.T) {
	t.Parallel()
	shapes := map[string]Table{"graph_tuples": {Name: "graph_tuples", Key: []string{"seq"}, Serial: map[string]string{"seq": "graph_tuples.seq"}}}
	wrote := func(state, answer int) []Change {
		return []Change{{Table: "graph_tuples", Op: "INSERT", Xact: "700", New: row("seq", state, "kind", "state")},
			{Table: "graph_tuples", Op: "INSERT", Xact: "700", New: row("seq", answer, "kind", "answer")}}
	}
	namedOnly(t, stored(onePlainRequest(), 0, shapes, wrote(1, 2), wrote(5, 6)))
	got := stored(onePlainRequest(), 0, shapes, wrote(1, 2), wrote(6, 5))
	want := []Difference{{Request: 0, Where: "table graph_tuples column seq", Row: "seq=2", Base: `after {"kind":"state"}`, Head: `before {"kind":"state"}`}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestASerialNumberMatchesThroughTheMapOnceAnEarlierRowShiftedIt(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	shifted := stored(run, 0, tableKeys,
		[]Change{
			event(41, "issue_key", "ACME-1", 4, "comment.created", `{}`),
			{Table: "issue_last_event", Op: "UPDATE", Old: row("issue_key", "ACME-1", "event_id", 40), New: row("issue_key", "ACME-1", "event_id", 41)},
		},
		[]Change{
			event(42, "issue_key", "ACME-1", 4, "comment.created", `{}`),
			{Table: "issue_last_event", Op: "UPDATE", Old: row("issue_key", "ACME-1", "event_id", 40), New: row("issue_key", "ACME-1", "event_id", 42)},
		})
	if len(shifted) != 0 {
		t.Fatalf("an event numbered one later on the head, and the row that names it: got %+v, want no difference", shifted)
	}
	got := stored(run, 0, tableKeys,
		[]Change{{Table: "issue_last_event", Op: "UPDATE", Old: row("issue_key", "ACME-2", "event_id", 40), New: row("issue_key", "ACME-2", "event_id", 41)}},
		[]Change{{Table: "issue_last_event", Op: "UPDATE", Old: row("issue_key", "ACME-2", "event_id", 40), New: row("issue_key", "ACME-2", "event_id", 43)}})
	want := []Difference{{Request: 0, Where: "table issue_last_event column event_id", Row: "issue_key=ACME-2", Base: "41", Head: "43"}}
	if !slices.Equal(got, want) {
		t.Fatalf("a row that names another event: got %+v, want %+v", got, want)
	}
}

// The settlement clears a save's mark in the save's own transaction or in a later one. Each write of the mark
// is the same on both sides, each save's own transaction marks its document on both sides or on neither, and
// no mark is cleared before the save it stands for.
func TestASettlementsMarkIsComparedButForWhichTransactionClearsIt(t *testing.T) {
	t.Parallel()
	shapes := map[string]Table{
		settlementMarks: {Key: []string{"artifact_id"}}, documentUpdates: {Key: []string{"artifact_id", "version"}}, "issues": {Key: []string{"key"}},
	}
	marked := func(table, xact, key, actor string) Change {
		return Change{Table: table, Op: "INSERT", Xact: xact, New: row(shapes[table].Key[0], key, "last_actor", actor)}
	}
	cleared := func(table, xact, key, actor string) Change {
		return Change{Table: table, Op: "DELETE", Xact: xact, Old: row(shapes[table].Key[0], key, "last_actor", actor)}
	}
	again := func(xact, key, before, actor string) Change {
		return Change{Table: settlementMarks, Op: "UPDATE", Xact: xact, Old: row("artifact_id", key, "last_actor", before), New: row("artifact_id", key, "last_actor", actor)}
	}
	saved := func(xact string, version int) Change {
		return Change{Table: documentUpdates, Op: "INSERT", Xact: xact, New: row("artifact_id", "a", "version", version)}
	}
	once := []Change{marked(settlementMarks, "7", "a", "ann"), saved("7", 1), cleared(settlementMarks, "7", "a", "ann")}
	early := []Change{marked(settlementMarks, "7", "a", "ann"), cleared(settlementMarks, "8", "a", "ann"), saved("9", 1)}
	const used = "table doc_settlements_pending artifact_id=a"
	const unmarked = "marked by its own transaction not marked by its own transaction"
	for _, c := range []struct {
		name       string
		base, head []Change
		want       []string
		noted      []string
	}{
		{name: "cleared in one transaction and in two", base: once,
			head: []Change{marked(settlementMarks, "8", "a", "ann"), saved("8", 1), cleared(settlementMarks, "9", "a", "ann")}, noted: []string{used}},
		{name: "cleared alike", base: once, head: once},
		{name: "cleared before its save on the head", base: []Change{marked(settlementMarks, "7", "a", "ann"), saved("8", 1), cleared(settlementMarks, "9", "a", "ann")},
			head: early, want: []string{"cleared by a later transaction cleared before its save"}},
		{name: "cleared before its save on both sides", base: early, head: early, want: []string{"cleared before its save cleared before its save"}},
		{name: "cleared between two saves on the base alone",
			base: append(slices.Clone(once), marked(settlementMarks, "8", "a", "bob"), saved("8", 2), cleared(settlementMarks, "8", "a", "bob")),
			head: []Change{marked(settlementMarks, "9", "a", "ann"), saved("9", 1), again("10", "a", "ann", "bob"), saved("10", 2), cleared(settlementMarks, "11", "a", "bob")},
			want: []string{"(absent) updated", "deleted (absent)", "inserted (absent)"}, noted: []string{used}},
		{name: "set after its save has committed on the head", base: []Change{marked(settlementMarks, "7", "a", "ann"), saved("7", 1), cleared(settlementMarks, "8", "a", "ann")},
			head: []Change{saved("9", 1), marked(settlementMarks, "10", "a", "ann"), cleared(settlementMarks, "11", "a", "ann")}, want: []string{unmarked}},
		{name: "set for two saves by the first and cleared before the second commits on the head",
			base: []Change{marked(settlementMarks, "7", "a", "ann"), saved("7", 1), again("8", "a", "ann", "bob"), saved("8", 2), cleared(settlementMarks, "9", "a", "bob")},
			head: []Change{marked(settlementMarks, "10", "a", "ann"), again("10", "a", "ann", "bob"), saved("10", 1), cleared(settlementMarks, "11", "a", "bob"), saved("12", 2)},
			want: []string{unmarked}},
		{name: "never set on the head", base: once, head: []Change{saved("8", 1)}, want: []string{"deleted (absent)", "inserted (absent)", unmarked}},
		{name: "left on the head", base: once, head: []Change{marked(settlementMarks, "8", "a", "ann"), saved("8", 1)}, want: []string{"deleted (absent)"}},
		{name: "set by another actor on the head", base: once,
			head: []Change{marked(settlementMarks, "8", "a", "bob"), saved("8", 1), cleared(settlementMarks, "8", "a", "bob")}, want: []string{`"ann" "bob"`, `"ann" "bob"`}},
		{name: "set on another document on the head", base: once,
			head: []Change{marked(settlementMarks, "8", "b", "ann"), saved("8", 1), cleared(settlementMarks, "8", "b", "ann")},
			want: []string{"(absent) deleted", "(absent) inserted", "deleted (absent)", "inserted (absent)", unmarked}},
		{name: "another table's row that others could read on the head",
			base: []Change{marked("issues", "7", "TOUR1-1", "ann"), cleared("issues", "7", "TOUR1-1", "ann")},
			head: []Change{marked("issues", "8", "TOUR1-1", "ann"), cleared("issues", "9", "TOUR1-1", "ann")}, want: []string{"(absent) deleted", "(absent) inserted"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			run := onePlainRequest()
			run.SetRequest("", 0)
			left, leftUndone := run.Fold(shapes, c.base)
			right, rightUndone := run.Fold(shapes, c.head)
			pairs := run.PairRows(shapes, left, right)
			var got, noted []string
			for _, one := range run.RowDifferences(pairs) {
				got = append(got, one.Base+" "+one.Head)
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("the differences are %q, want %q", got, c.want)
			}
			for _, one := range run.Passed() {
				if one.Rule == aSettleMark.Name {
					noted = append(noted, one.Place)
				}
			}
			if !slices.Equal(noted, c.noted) {
				t.Errorf("the rule is named for %q, want %q", noted, c.noted)
			}
			if stepped := run.SteppedOtherwise(pairs, [2]map[string][]int{leftUndone, rightUndone}); len(got) == 0 && len(stepped) > 0 {
				t.Errorf("the rows written in other steps are %+v, want none", stepped)
			}
		})
	}
}

// A batch of the search index takes what the queue holds when it starts, so one side can write in one batch
// what the other writes in two. A row of the index is compared as the last batch leaves it, and each write that
// another transaction makes of it is compared as every row's is.
func TestTheSearchIndexsRowsAreComparedAsItsLastBatchLeavesThem(t *testing.T) {
	t.Parallel()
	const counts, items = "search_word_counts", "search_items"
	shapes := map[string]Table{counts: {Name: counts, Key: []string{"project_key", "word"}}, items: {Name: items, Key: []string{"kind", "id"}},
		indexQueue: {Name: indexQueue, Key: []string{"kind", "item_id"}}, countsQueue: {Name: countsQueue, Key: []string{"id"}}}
	first := func(items int) Change {
		return Change{Table: counts, Op: "INSERT", New: row("project_key", "ACME", "word", "east", "items", items)}
	}
	again := func(before, items int) Change {
		return Change{Table: counts, Op: "UPDATE", Old: row("project_key", "ACME", "word", "east", "items", before), New: row("project_key", "ACME", "word", "east", "items", items)}
	}
	item := func(name, project, subject string) map[string]any {
		return row("kind", "document", "id", "a", "name", name, "project_key", project, "subject_project", subject)
	}
	turned := func(was, is map[string]any) Change { return Change{Table: items, Op: "UPDATE", Old: was, New: is} }
	made := func(xact string, writes ...Change) []Change {
		for k := range writes {
			writes[k].Xact = xact
		}
		return writes
	}
	batch := func(xact, taken string, writes ...Change) []Change {
		for _, id := range strings.Fields(taken) {
			writes = append(writes, Change{Table: indexQueue, Op: "DELETE", Old: row("kind", "document", "item_id", id)})
		}
		return made(xact, writes...)
	}
	left := func(id, items int) Change {
		return Change{Table: countsQueue, Op: "INSERT", New: row("id", id, "project_key", "ACME", "items", items)}
	}
	added := func(id, items int) Change {
		return Change{Table: countsQueue, Op: "DELETE", Old: row("id", id, "project_key", "ACME", "items", items)}
	}
	const ofCounts, ofItems, ofChanges = "table search_word_counts", "table search_items", "table search_word_changes"
	for name, tc := range map[string]struct {
		base, head []Change
		want       []string
		stepped    []Rewrite
		named      []string
	}{
		"in one batch and in two": {base: batch("7", "a b", first(3)), head: slices.Concat(batch("8", "a", first(2)), batch("9", "b", again(2, 3))),
			stepped: []Rewrite{{Table: counts, Base: 1, Head: 2}}, named: []string{ofCounts}},
		"in one batch and in two, whose counts a pass adds once and twice": {
			base:    slices.Concat(batch("7", "a b", left(1, 3)), made("8", first(3), added(1, 3))),
			head:    slices.Concat(batch("9", "a", left(1, 2)), made("10", first(2), added(1, 2)), batch("11", "b", left(2, 1)), made("12", again(2, 3), added(2, 1))),
			stepped: []Rewrite{{Table: counts, Base: 1, Head: 2}, {Table: countsQueue, Head: 2}}, named: []string{ofChanges, ofCounts}},
		"in two batches that undo each other": {base: batch("7", "a b"), head: slices.Concat(batch("8", "a", again(3, 2)), batch("9", "b", again(2, 3))),
			stepped: []Rewrite{{Table: counts, Head: 2}}, named: []string{ofCounts}},
		"in two batches that count another word": {base: batch("7", "a b", first(3)), head: slices.Concat(batch("8", "a", first(2)), batch("9", "b", again(2, 4))),
			want: []string{ofCounts + " column items"}, named: []string{ofCounts}},
		"in one batch after another transaction's write and in two around it": {
			base: slices.Concat(made("6", turned(item("x", "OLD", "OLD"), item("x", "OLD", "NEW"))), batch("7", "a b", turned(item("x", "OLD", "NEW"), item("y", "NEW", "NEW")))),
			head: slices.Concat(batch("8", "b", turned(item("x", "OLD", "OLD"), item("y", "OLD", "OLD"))), made("9", turned(item("y", "OLD", "OLD"), item("y", "OLD", "NEW"))),
				batch("10", "a", turned(item("y", "OLD", "NEW"), item("y", "NEW", "NEW")))),
			stepped: []Rewrite{{Table: items, Base: 1, Head: 2}}, named: []string{ofItems}},
		"with the row's key for row security left to the batch on the head": {
			base: slices.Concat(made("6", turned(item("x", "OLD", "OLD"), item("x", "OLD", "NEW"))), batch("7", "a", turned(item("x", "OLD", "NEW"), item("x", "NEW", "NEW")))),
			head: batch("8", "a", turned(item("x", "OLD", "OLD"), item("x", "NEW", "NEW"))), want: []string{ofItems}},
		"with one write that the base's own transaction makes and the head leaves to the batch": {
			base: slices.Concat(made("6", turned(item("x", "OLD", "OLD"), item("x", "NEW", "NEW"))), batch("7", "a b", first(3))),
			head: batch("8", "a b", turned(item("x", "OLD", "OLD"), item("x", "NEW", "NEW")), first(3)), want: []string{ofItems, ofItems}},
		"in two batches that also undo the write another transaction made between them": {
			base: slices.Concat(made("6", turned(item("x", "OLD", "OLD"), item("x", "OLD", "NEW"))), batch("7", "a b")),
			head: slices.Concat(batch("8", "a", turned(item("x", "OLD", "OLD"), item("y", "OLD", "OLD"))), made("9", turned(item("y", "OLD", "OLD"), item("y", "OLD", "NEW"))),
				batch("10", "b", turned(item("y", "OLD", "NEW"), item("x", "OLD", "OLD")))),
			want: []string{ofItems, ofItems + " column subject_project at the request's end"}, named: []string{ofItems}},
		"with a wrong project that another transaction puts right on the head": {
			base: batch("7", "a", turned(item("x", "OLD", "NEW"), item("x", "NEW", "NEW"))),
			head: slices.Concat(batch("8", "a", turned(item("x", "OLD", "NEW"), item("x", "WRONG", "NEW"))), made("9", turned(item("x", "WRONG", "NEW"), item("x", "NEW", "NEW")))),
			want: []string{ofItems + " column project_key", ofItems}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := onePlainRequest()
			run.SetRequest("", 0)
			left, leftUndone := run.Fold(shapes, tc.base)
			right, rightUndone := run.Fold(shapes, tc.head)
			pairs := run.PairRows(shapes, left, right)
			found := run.RowDifferences(pairs)
			if len(found) > 0 {
				found = append(found, run.ByWrite(shapes, pairs, tc.base, tc.head)...)
			}
			namedOnly(t, found, tc.want...)
			var named []string
			for _, one := range run.Passed() {
				if one.Rule == aSplitBatch.Name && one.ByRequest && one.Request == 0 {
					named = append(named, one.Place)
				}
			}
			if !slices.Equal(named, tc.named) {
				t.Errorf("the rule is named for %q, want %q", named, tc.named)
			}
			if len(tc.want) > 0 {
				return
			}
			if stepped := run.SteppedOtherwise(pairs, [2]map[string][]int{leftUndone, rightUndone}); !slices.Equal(stepped, tc.stepped) {
				t.Errorf("the rows written in other steps are %+v, want %+v", stepped, tc.stepped)
			}
		})
	}
}

// Two transactions of a request that write one row in the other order write the same rows and leave another.
func TestARowThatARequestLeavesOtherwiseIsNamed(t *testing.T) {
	t.Parallel()
	shapes := map[string]Table{"issues": {Name: "issues", Key: []string{"key"}}}
	set := func(xact, before, status string) Change {
		return Change{Table: "issues", Op: "UPDATE", Xact: xact, Old: row("key", "ACME-1", "status", before, "title", "x"), New: row("key", "ACME-1", "status", status, "title", "x")}
	}
	gone := func(xact, status string) Change {
		return Change{Table: "issues", Op: "DELETE", Xact: xact, Old: row("key", "ACME-1", "status", status, "title", "x")}
	}
	made := func(xact, status string) Change {
		return Change{Table: "issues", Op: "INSERT", Xact: xact, New: row("key", "ACME-1", "status", status, "title", "x")}
	}
	titled := func(xact, status string) Change {
		return Change{Table: "issues", Op: "UPDATE", Xact: xact, Old: row("key", "ACME-1", "status", status, "title", "x"), New: row("key", "ACME-1", "status", status, "title", "y")}
	}
	for name, tc := range map[string]struct {
		base, head []Change
		want       []string
	}{
		"one order":          {[]Change{set("7", "open", "held"), set("8", "held", "done")}, []Change{set("7", "open", "held"), set("8", "held", "done")}, nil},
		"the other order":    {[]Change{set("7", "open", "held"), set("8", "held", "done")}, []Change{set("7", "open", "done"), set("8", "done", "held")}, []string{"table issues column status at the request's end"}},
		"deleted at the end": {[]Change{made("7", "open"), gone("8", "open")}, []Change{gone("7", "open"), made("8", "open")}, []string{"table issues at the request's end"}},
		"the other order, with another column written after both": {[]Change{set("7", "open", "held"), set("8", "held", "done"), titled("9", "done")},
			[]Change{set("7", "open", "done"), set("8", "done", "held"), titled("9", "held")}, []string{"table issues column status at the request's end"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			namedOnly(t, stored(onePlainRequest(), 0, shapes, tc.base, tc.head), tc.want...)
		})
	}
}

func TestALeftOutTableIsNotCompared(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := stored(run, 0, tableKeys,
		[]Change{{Table: "duty_holds", Op: "UPDATE", Old: row("name", "dispatch-outbox", "holder", "a"), New: row("name", "dispatch-outbox", "holder", "b")}},
		nil)
	if len(got) != 0 {
		t.Fatalf("got %+v, want no difference", got)
	}
}
