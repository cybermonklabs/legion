package generate_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/generate"
)

const (
	checkID = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	askID   = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01"
	keyID   = "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"
)

// A drive can read an id, or an event's number, from its store and name it in a request, though no
// answer ever showed it: each served side made its own. The recorder names the row that holds each
// id a request names, once, and nothing for an id no row holds.
func TestARequestNamesTheRowOfEachIDItNamesFirst(t *testing.T) {
	t.Parallel()
	var namer generate.Namer
	namer.Wrote([]sidebyside.Change{
		{Table: "near_copy_checks", Op: "INSERT", New: json.RawMessage(`{"id":"` + checkID + `","issue_key":"TOUR1-1"}`)},
		{Table: "asks", Op: "INSERT", New: json.RawMessage(`{"id":"` + askID + `","issue_key":"TOUR1-1"}`)},
		{Table: "events", Op: "INSERT", New: json.RawMessage(`{"id":41,"issue_key":"TOUR1-1","seq":3}`)},
		{Table: "document_blocks", Op: "INSERT", New: json.RawMessage(`{"id":41,"position":0}`)},
	})
	named := func(request sidebyside.Request) []string {
		var values []string
		for _, name := range namer.Names(request) {
			values = append(values, name.Table+" "+name.Value+" "+string(name.Row))
		}
		return values
	}
	read := sidebyside.Request{Method: http.MethodGet, Target: "/api/v2/near-copy-checks/" + checkID, Header: http.Header{"Idempotency-Key": {keyID}}}
	if got, want := named(read), []string{"near_copy_checks " + checkID + ` {"id":"` + checkID + `","issue_key":"TOUR1-1"}`}; !slices.Equal(got, want) {
		t.Errorf("the read of a check only the store showed names %q, want %q", got, want)
	}
	if got := named(read); len(got) != 0 {
		t.Errorf("the same read again names %q, want nothing: the sides know the id by then", got)
	}
	agreed := sidebyside.Request{Method: http.MethodPut, Target: "/api/v1/asks/" + askID + "/agreement", Body: []byte(`{"agreed":true,"answer_event_id":41}`)}
	if got, want := named(agreed), []string{"asks " + askID + ` {"id":"` + askID + `","issue_key":"TOUR1-1"}`, `events 41 {"id":41,"issue_key":"TOUR1-1","seq":3}`}; !slices.Equal(got, want) {
		t.Errorf("the agreement with an ask's answer names %q, want %q", got, want)
	}
	if got := named(sidebyside.Request{Method: http.MethodPost, Target: "/api/v2/asks", Body: []byte(`{"limit":41}`)}); len(got) != 0 {
		t.Errorf("a number that is no event's names %q, want nothing", got)
	}
}

// A replayed update or delete names its row by an id too.
func TestAReplayNamesTheRowsItChangesAndNoneOfItsOwn(t *testing.T) {
	t.Parallel()
	var namer generate.Namer
	namer.Wrote([]sidebyside.Change{{Table: "near_copy_checks", Op: "INSERT", New: json.RawMessage(`{"id":"` + checkID + `"}`)}})
	names := namer.Names(sidebyside.Request{Replay: []sidebyside.Change{
		{Table: "near_copy_checks", Op: "UPDATE", Old: json.RawMessage(`{"id":"` + checkID + `","state":"done"}`), New: json.RawMessage(`{"id":"` + checkID + `","state":"failed"}`), Depth: 1},
		{Table: "asks", Op: "INSERT", New: json.RawMessage(`{"id":"` + askID + `"}`), Depth: 1},
	}})
	if len(names) != 1 || names[0].Value != checkID {
		t.Fatalf("the replay names %+v, want the check alone: the ask is the replay's own row", names)
	}
}

// An ask's insert makes a row of each queue that a trigger fills, with the ask's own id: the id names
// the ask, whichever of them the change log holds first, and a replayed ask's queue rows name nothing.
func TestAnIDNamesTheRowThatMadeItAndNoQueuesRow(t *testing.T) {
	t.Parallel()
	insert := func(table, id string, depth int) sidebyside.Change {
		return sidebyside.Change{Table: table, Op: "INSERT", New: json.RawMessage(`{"id":"` + id + `","kind":"ask"}`), Depth: depth}
	}
	var namer generate.Namer
	namer.Wrote([]sidebyside.Change{insert("refs_forms_owed", askID, 2), insert("asks", askID, 1), insert("refs_store_forms_owed", askID, 2)})
	namer.Wrote([]sidebyside.Change{insert("search_items", askID, 1)})
	namer.Names(sidebyside.Request{Replay: []sidebyside.Change{insert("asks", keyID, 1), insert("refs_store_forms_owed", keyID, 2)}})
	namer.Wrote([]sidebyside.Change{insert("refs_store_forms_owed", keyID, 2)})
	names := namer.Names(sidebyside.Request{Method: http.MethodPost, Target: "/api/v2/asks/" + askID + "/replies", Body: []byte(`{"about":"` + keyID + `"}`)})
	if len(names) != 1 || names[0].Value != askID || names[0].Table != "asks" {
		t.Fatalf("the reply names %+v, want the first ask by its row of asks, and not the replayed one", names)
	}
}

// Two rows can differ in no more than their ids and times, a replayed row among them: the name of one says
// which of them it is, in the order the recorder wrote them.
func TestANameSaysWhichOfTheRowsAlikeButForIDsAndTimesItIs(t *testing.T) {
	t.Parallel()
	node := func(id, made, state string) sidebyside.Change {
		return sidebyside.Change{Table: "workflow_nodes", Op: "INSERT", Depth: 1,
			New: json.RawMessage(`{"id":"` + id + `","made_at":"` + made + `","kind":"plan","state":"` + state + `"}`)}
	}
	const replayed, other = "11111111-2222-4333-8444-555555555555", "66666666-7777-4888-9999-aaaaaaaaaaaa"
	var namer generate.Namer
	namer.Wrote([]sidebyside.Change{node(askID, "2026-12-30T06:28:46.1+00:00", "live"), node(other, "2026-12-30T06:28:46.2+00:00", "retired")})
	namer.Names(sidebyside.Request{Replay: []sidebyside.Change{node(replayed, "2026-12-30T06:28:47+00:00", "live")}})
	namer.Wrote([]sidebyside.Change{node(checkID, "2026-12-30T06:28:48.115212+00:00", "live")})
	names := namer.Names(sidebyside.Request{Method: http.MethodPut, Target: "/api/v2/plans/" + checkID + "/" + other})
	if len(names) != 2 {
		t.Fatalf("the request names %+v, want the two plans", names)
	}
	for k, want := range [][2]int{{2, 3}, {0, 1}} {
		if got := [2]int{names[k].Place, names[k].Alike}; got != want {
			t.Errorf("name %d is at place %d of %d alike, want place %d of %d", k, got[0], got[1], want[0], want[1])
		}
	}
}

// A state can name a row too, such as the document whose room the server closes.
func TestAStateNamesTheRowOfTheIDItHolds(t *testing.T) {
	t.Parallel()
	var namer generate.Namer
	namer.Wrote([]sidebyside.Change{{Table: "artifacts", Op: "INSERT", New: json.RawMessage(`{"id":"` + askID + `","slug":"notes"}`)}})
	names := namer.Names(sidebyside.Request{State: &sidebyside.State{Evicted: askID}})
	if len(names) != 1 || names[0].Value != askID || names[0].Table != "artifacts" {
		t.Fatalf("the state names %+v, want the document whose room it closes", names)
	}
}
