package model

import (
	"encoding/json"
	"slices"
	"testing"
)

// c-hierarchy's tree: p of A, c3 of private C under p, g2 of A under c3; c1 of A under p, g1 of B
// under c1, k of A under g1. R sees A and B, M sees A, B and C.
var (
	cutProjects = IssueProjects{"P": "AA", "C1": "AA", "C3": "CC", "G1": "BB", "G2": "AA", "K": "AA"}
	cutOutside  = &Viewer{Person: "r", Open: true, Sees: []string{"AA", "BB"}}
	cutMember   = &Viewer{Person: "m", Open: true, Sees: []string{"AA", "BB", "CC"}}
)

// A chain is cut before the first entry its reader may not read, and that entry and every entry
// above it are left out: g2's [c3, p] reads [] outside C and [c3, p] to a member of C, k's
// [g1, c1, p] reads whole to both, an unknown chain stays unknown, a chain cut whole is the known
// empty one, and a key no row holds is read by nobody, the server's own viewer included.
//
// Negative control: a CutAncestry that drops only the entries the reader may not read
// (slices.DeleteFunc over the chain) gives R [P] for g2 and fails the row "g2 outside C" with
// `= [P], want []`, which is c-hierarchy's control (n).
func TestAChainIsCutBeforeTheFirstEntryItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		viewer *Viewer
		chain  []string
		want   []string
	}{
		{"g2 outside C", cutOutside, []string{"C3", "P"}, []string{}},
		{"g2 to a member of C", cutMember, []string{"C3", "P"}, []string{"C3", "P"}},
		{"k outside C", cutOutside, []string{"G1", "C1", "P"}, []string{"G1", "C1", "P"}},
		{"a readable entry under a hidden one", cutOutside, []string{"G2", "C3", "P"}, []string{"G2"}},
		{"an unknown chain", cutOutside, nil, nil},
		{"a root's empty chain", cutOutside, []string{}, []string{}},
		{"a reader that resolved to none", nil, []string{"C1", "P"}, []string{}},
		{"a key no row holds, to the server", ServerViewer, []string{"C1", "GONE", "P"}, []string{"C1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := CutAncestry(row.chain, func(key string) bool { return row.viewer.ReadsIssue(cutProjects, key) })
			if (got == nil) != (row.want == nil) || !slices.Equal(got, row.want) {
				t.Errorf("CutAncestry(%#v) = %#v, want %#v", row.chain, got, row.want)
			}
		})
	}
}

// An event read by a reader outside C gives that reader g2 with no parent and an empty chain, on
// issue_list and on an issue.updated payload alike, and keeps every other member of the payload;
// a member of C is given the event itself, unchanged; a reader that resolved to no viewer is given
// every named key cut, an absent (unknown) chain staying absent; and a parent the event does not
// know stays absent for every reader, never null. The stored event is never written: its
// issue_list and its payload read as stored after every cut.
//
// Negative control: a CutAncestryFor that cuts issue_list alone leaves the payload's parent "C3"
// and fails the row "outside C" with `payload parent = "C3", want null`, which is c-hierarchy's
// control (m) on the payload.
func TestAnEventIsCutForItsReaderAndTheStoredEventIsNeverWritten(t *testing.T) {
	t.Parallel()
	const stored = `{"key":"G2","title":"g2","parent":"C3","ancestors":["C3","P"],"changed":["title"],"priority":null}`
	parent := "C3"
	event := Event{
		ID: 9, Type: "issue.updated", Payload: json.RawMessage(stored),
		IssueList: &EventIssueList{Status: "todo", Labels: []string{"L"}, Parent: KnownParent(&parent), Ancestors: []string{"C3", "P"}},
	}
	requireStored := func(t *testing.T) {
		t.Helper()
		if raw := string(event.Payload.(json.RawMessage)); raw != stored {
			t.Fatalf("the stored payload reads %s after a cut, want %s", raw, stored)
		}
		if string(event.IssueList.Parent) != `"C3"` || !slices.Equal(event.IssueList.Ancestors, []string{"C3", "P"}) {
			t.Fatalf("the stored issue_list reads %+v after a cut, want parent C3 and ancestors [C3 P]", *event.IssueList)
		}
	}
	payloadOf := func(t *testing.T, cut Event) map[string]json.RawMessage {
		t.Helper()
		members := map[string]json.RawMessage{}
		if err := json.Unmarshal(cut.Payload.(json.RawMessage), &members); err != nil {
			t.Fatalf("decode the cut payload %v: %v", cut.Payload, err)
		}
		return members
	}

	t.Run("outside C", func(t *testing.T) {
		t.Parallel()
		cut, changed, err := event.CutAncestryFor(cutOutside, cutProjects)
		if err != nil || !changed {
			t.Fatalf("CutAncestryFor(R) = changed %t, %v; want a cut", changed, err)
		}
		if string(cut.IssueList.Parent) != "null" || cut.IssueList.Ancestors == nil || len(cut.IssueList.Ancestors) != 0 {
			t.Errorf("issue_list = %+v, want parent null and ancestors []", *cut.IssueList)
		}
		if encoded, _ := json.Marshal(cut.IssueList); string(encoded) != `{"status":"todo","labels":["L"],"assignee":null,"parent":null,"ancestors":[]}` {
			t.Errorf("issue_list encodes as %s", encoded)
		}
		members := payloadOf(t, cut)
		if string(members["parent"]) != "null" {
			t.Errorf("payload parent = %s, want null", members["parent"])
		}
		if string(members["ancestors"]) != "[]" {
			t.Errorf("payload ancestors = %s, want []", members["ancestors"])
		}
		if string(members["title"]) != `"g2"` || string(members["changed"]) != `["title"]` || string(members["priority"]) != "null" || len(members) != 6 {
			t.Errorf("payload = %v, want every other member as stored", members)
		}
		requireStored(t)
	})
	t.Run("a member of C", func(t *testing.T) {
		t.Parallel()
		cut, changed, err := event.CutAncestryFor(cutMember, cutProjects)
		if err != nil || changed {
			t.Fatalf("CutAncestryFor(M) = changed %t, %v; want the event as it is", changed, err)
		}
		if string(cut.Payload.(json.RawMessage)) != stored || cut.IssueList != event.IssueList {
			t.Errorf("M is given %+v, want the stored event itself", cut)
		}
		requireStored(t)
	})
	t.Run("no viewer", func(t *testing.T) {
		t.Parallel()
		unknown := Event{ID: 10, Type: "comment.created", Payload: json.RawMessage(`{"id":"c1","parent":"C3"}`),
			IssueList: &EventIssueList{Status: "todo", Parent: KnownParent(&parent)}}
		cut, changed, err := unknown.CutAncestryFor(nil, cutProjects)
		if err != nil || !changed || string(cut.IssueList.Parent) != "null" || cut.IssueList.Ancestors != nil {
			t.Fatalf("CutAncestryFor(nil) of an unknown chain = %+v, changed %t, %v; want parent null and ancestors still absent", cut.IssueList, changed, err)
		}
		if string(cut.Payload.(json.RawMessage)) != `{"id":"c1","parent":"C3"}` {
			t.Errorf("a comment.created payload reads %s, want it as stored: only issue payloads name their issue's parent", cut.Payload)
		}
		if string(unknown.IssueList.Parent) != `"C3"` {
			t.Errorf("the stored issue_list was written: parent %s", unknown.IssueList.Parent)
		}
	})
	// Negative control: a cut that writes null wherever the reader reads no parent turns this
	// unknown parent into a root, and fails with `parent = null, want absent`.
	t.Run("an unknown parent", func(t *testing.T) {
		t.Parallel()
		older := Event{ID: 11, Type: "comment.created", IssueList: &EventIssueList{Status: "todo", Ancestors: []string{"C3", "P"}}}
		for name, viewer := range map[string]*Viewer{"outside C": cutOutside, "a member of C": cutMember, "no viewer": nil} {
			cut, _, err := older.CutAncestryFor(viewer, cutProjects)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if cut.IssueList.Parent != nil {
				t.Errorf("%s: parent = %s, want absent", name, cut.IssueList.Parent)
			}
			encoded, _ := json.Marshal(cut.IssueList)
			if members := map[string]json.RawMessage{}; json.Unmarshal(encoded, &members) != nil || members["parent"] != nil {
				t.Errorf("%s: issue_list encodes as %s, want no parent member", name, encoded)
			}
		}
	})
}

// A parent member reads in three states: a key, null for a known root, and absent for one the
// event does not know; KnownParent writes the first two, and a member that is neither a key nor
// null is an error, which a cut reads as no member.
//
// Negative control: a ParentKey that answers known for an absent member reads an older event's
// unknown parent as a root, and fails the row "absent" with `= <nil>, true, want <nil>, false`.
func TestAParentMemberReadsInThreeStates(t *testing.T) {
	t.Parallel()
	child := "ACME-2"
	for _, row := range []struct {
		name   string
		parent json.RawMessage
		key    *string
		known  bool
	}{
		{"a key", KnownParent(&child), &child, true},
		{"a known root", KnownParent(nil), nil, true},
		{"absent", nil, nil, false},
	} {
		key, known, err := EventIssueList{Parent: row.parent}.ParentKey()
		if err != nil || known != row.known || (key == nil) != (row.key == nil) || (key != nil && *key != *row.key) {
			t.Errorf("%s: ParentKey() = %v, %t, %v, want %v, %t", row.name, key, known, err, row.key, row.known)
		}
	}
	if _, _, err := (EventIssueList{Parent: json.RawMessage(`7`)}).ParentKey(); err == nil {
		t.Errorf("ParentKey of a number answers no error")
	}
	if cut, changed := (EventIssueList{Parent: json.RawMessage(`7`)}).CutFor(cutMember, cutProjects); !changed || cut.Parent != nil {
		t.Errorf("a cut of a parent member that names no key = %s, changed %t, want absent", cut.Parent, changed)
	}
}

// The keys a read names are each event's issue_list parent and ancestors and an issue payload's
// top-level parent and ancestors, once each; another kind's payload names none.
//
// Negative control: an IssueKeysNamedBy that reads issue_list alone misses PAYLOAD-1, the payload's
// own parent, and fails with `named [...], want [...]`.
func TestTheKeysAReadNamesAreEveryParentAndAncestorItsEventsCarry(t *testing.T) {
	t.Parallel()
	parent := "C3"
	events := []Event{
		{Type: "issue.created", Payload: json.RawMessage(`{"key":"G2","parent":"PAYLOAD-1","ancestors":["PAYLOAD-1","P"]}`),
			IssueList: &EventIssueList{Parent: KnownParent(&parent), Ancestors: []string{"C3", "P"}}},
		{Type: "comment.created", Payload: json.RawMessage(`{"parent":"NOT-NAMED"}`)},
		{Type: "project.created", Payload: map[string]any{"key": "AA"}},
	}
	named, err := IssueKeysNamedBy(events)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(named)
	if want := []string{"C3", "P", "PAYLOAD-1"}; !slices.Equal(named, want) {
		t.Errorf("named %v, want %v", named, want)
	}
}
