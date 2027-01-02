package issuecmd

import (
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const statedClose = "reason posted as a comment in the same write"

func issueRead(status string, members map[string]any) cmdtest.Reply {
	read := map[string]any{"key": "DSP-1", "project": "DSP", "status": status, "parent": nil, "last_seq": 7, "labels": []string{},
		"external_links": []any{}, "advances_revision": 3, "due_date": nil, "closed_at": nil}
	for name, value := range members {
		read[name] = value
	}
	return cmdtest.JSON(read)
}

func stateAnswer(status string, changed ...map[string]any) cmdtest.Reply {
	return cmdtest.JSON(map[string]any{"issue": map[string]any{"key": "DSP-1", "status": status}, "changed": changed})
}

func entry(key, status string, parent any) map[string]any {
	return map[string]any{"key": key, "status": status, "parent": parent, "previous_last_seq": 4}
}

func requireCall(t *testing.T, x *cmdtest.Exec, i int, name string, query url.Values, body string) {
	t.Helper()
	if i >= len(x.Calls) || x.Calls[i].Name != name {
		t.Fatalf("call %d is not %s: %v", i, name, x.Names())
	}
	in := x.Calls[i].In
	if name != "list-issue" && name != "resolve-issue" && !reflect.DeepEqual(in.Path, map[string]string{"key": "DSP-1"}) {
		t.Fatalf("%s path = %v", name, in.Path)
	}
	if len(query)+len(in.Query) > 0 && !reflect.DeepEqual(in.Query, query) {
		t.Fatalf("%s query = %v, want %v", name, in.Query, query)
	}
	if body == "" {
		if in.Body != nil {
			t.Fatalf("%s sent body %#v", name, in.Body)
		}
		return
	}
	requireBody(t, in.Body, body)
}

var readQuery = url.Values{"exclude": {"artifacts"}}

var readChildrenQuery = url.Values{"exclude": {"artifacts"}, "include": {"children"}}

func TestIssueUpdateFieldsGoToUpdateIssue(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"read-issue":   {issueRead("todo", nil)},
		"update-issue": {cmdtest.JSON(map[string]any{"key": "DSP-1", "status": "todo", "title": "New", "labels": []string{"a", "b"}, "priority": 1, "last_seq": 8})},
	}}
	if err := runLeaf(t, x, "issue", "update", "DSP-1", "--title", "New", "--label", "a", "--label", "b", "--priority", "1"); err != nil {
		t.Fatal(err)
	}
	requireNames(t, x, "read-issue", "update-issue")
	requireCall(t, x, 0, "read-issue", readQuery, "")
	requireCall(t, x, 1, "update-issue", nil, `{"title":"New","labels":["a","b"],"priority":1,"actor":`+placeActor+`}`)
	if text, want := printedText(t, x), `DSP-1: title "New"; labels a, b; priority -> P1`; text != want {
		t.Fatalf("text %q\nwant %q", text, want)
	}
}

func TestIssueUpdateFieldTexts(t *testing.T) {
	links := []any{map[string]any{"url": "https://github.com/o/r/issues/1"}, map[string]any{"url": "https://example.com/b"}}
	for _, tc := range []struct {
		name   string
		args   []string
		read   map[string]any
		answer map[string]any
		body   string
		want   string
	}{
		{"clears", []string{"--clear-priority", "--clear-assignee", "--clear-parent", "--route", "", "--clear-due-date"}, nil,
			map[string]any{"priority": nil, "assignee": nil, "parent": nil, "route": nil, "due_date": nil},
			`{"priority":null,"assignee":null,"parent":null,"route":"","due_date":null}`,
			"DSP-1: priority cleared; assignee cleared; route cleared; parent cleared; due date cleared"},
		{"rank and labels add", []string{"--labels-add", "x", "--before", "DSP-3", "--after", "DSP-2"}, nil,
			map[string]any{"labels": []string{}},
			`{"labels_add":["x"],"rank":{"before":"DSP-3","after":"DSP-2"}}`,
			"DSP-1: labels none; rank -> after DSP-2, before DSP-3"},
		{"new link", []string{"--external-link", "https://example.com/c", "--external-link", "https://example.com/b"}, map[string]any{"external_links": links},
			map[string]any{"external_links": append(links, map[string]any{"url": "https://example.com/c"})},
			`{"external_links":[{"url":"https://github.com/o/r/issues/1"},{"url":"https://example.com/b"},{"url":"https://example.com/c"}]}`,
			"DSP-1: linked https://example.com/c (3 links)"},
		{"linked already", []string{"--external-link", "https://example.com/b"}, map[string]any{"external_links": links},
			map[string]any{"external_links": links},
			`{"external_links":[{"url":"https://github.com/o/r/issues/1"},{"url":"https://example.com/b"}]}`,
			"DSP-1: already linked https://example.com/b (2 links)"},
		{"links cleared", []string{"--clear-external-links"}, map[string]any{"external_links": links},
			map[string]any{"external_links": []any{}}, `{"external_links":[]}`, "DSP-1: external links cleared"},
		{"advances", []string{"--advance", "P-1", "--advance", "P-2", "--advances-revision", "3"}, nil,
			map[string]any{"advances": []any{map[string]any{"id": "P-1", "inherited": false}, map[string]any{"id": "P-0", "inherited": true}, map[string]any{"id": "P-2", "inherited": false}}},
			`{"advances":["P-1","P-2"],"advances_revision":3}`, "DSP-1: advances P-1, P-2"},
		{"components none", []string{"--components-json", `{"mode":"none","reason":"docs only"}`}, nil,
			map[string]any{"components": map[string]any{"mode": "none", "ids": []string{}, "reason": "docs only"}},
			`{"components":{"mode":"none","reason":"docs only"}}`, "DSP-1: components -> none (docs only)"},
		{"repo cleared", []string{"--repo", ""}, nil,
			map[string]any{"repo": nil, "resolved_repo": "acme/site"}, `{"repo":null}`, "DSP-1: repo cleared (resolves to acme/site)"},
		{"repo and due date", []string{"--repo", "acme/api", "--due-date", "2027-02-01", "--assignee", "a@example.com"}, nil,
			map[string]any{"repo": "acme/api", "due_date": "2027-02-01", "assignee": "a@example.com"},
			`{"repo":"acme/api","due_date":"2027-02-01","assignee":"a@example.com"}`,
			"DSP-1: assignee -> a@example.com; repo -> acme/api; due date -> 2027-02-01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := map[string]any{"key": "DSP-1", "status": "todo", "repo": "acme/site", "due_date": nil}
			for name, value := range tc.answer {
				answer[name] = value
			}
			x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"read-issue": {issueRead("todo", tc.read)}, "update-issue": {cmdtest.JSON(answer)}}}
			if err := runLeaf(t, x, append([]string{"issue", "update", "DSP-1"}, tc.args...)...); err != nil {
				t.Fatal(err)
			}
			requireNames(t, x, "read-issue", "update-issue")
			var body map[string]any
			_ = json.Unmarshal([]byte(tc.body), &body)
			body["actor"] = json.RawMessage(placeActor)
			requireCall(t, x, 1, "update-issue", nil, string(cmdtest.JSON(body).Body))
			if text := printedText(t, x); text != tc.want {
				t.Fatalf("text %q\nwant %q", text, tc.want)
			}
		})
	}
}

func TestIssueUpdateCloseSendsTheStateAndItsReasonInOneWrite(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"read-issue": {issueRead("in_progress", nil)},
		"set-state":  {stateAnswer("done", entry("DSP-1", "done", nil))},
	}}
	if err := runLeaf(t, x, "issue", "update", "DSP-1", "--status", "done", "--reason", "Shipped in #42"); err != nil {
		t.Fatal(err)
	}
	requireNames(t, x, "read-issue", "set-state")
	requireCall(t, x, 0, "read-issue", readQuery, "")
	requireCall(t, x, 1, "set-state", nil, `{"state":"done","reason":"Shipped in #42","expected_sequence":null,"actor":`+placeActor+`}`)
	if text, want := printedText(t, x), "DSP-1: "+statedClose+"; status in_progress -> done"; text != want {
		t.Fatalf("text %q\nwant %q", text, want)
	}
}

func TestIssueUpdateRefusedCloseWritesNothingElse(t *testing.T) {
	refusal := &dispatchclient.Error{Problem: dispatchwire.Problem{Status: 409, Code: "OPEN_BLOCKERS", Detail: "DSP-1 waits on DSP-2"}, Outcome: dispatchclient.NotApplied, Sent: true}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"read-issue": {issueRead("in_progress", nil)},
		"set-state":  {{Err: refusal}},
	}}
	err := runLeaf(t, x, "issue", "update", "DSP-1", "--status", "done", "--reason", "Shipped")
	if !errors.Is(err, refusal) {
		t.Fatalf("error = %v, want the refusal of set-state", err)
	}
	requireNames(t, x, "read-issue", "set-state")
	if len(x.Printed)+len(x.WrittenLines) != 0 {
		t.Fatalf("printed %+v", x.Printed)
	}
}

func TestIssueUpdateMixedWritesTheFieldsFirstAndTheStateLast(t *testing.T) {
	for _, tc := range []struct {
		name          string
		args          []string
		before        string
		update, state string
		answer        map[string]any
		status        string
		want          string
	}{
		{"fenced", []string{"--priority", "2", "--status", "todo", "--expected-sequence", "7"}, "backlog",
			`{"priority":2,"expected_sequence":7,"actor":` + placeActor + `}`,
			`{"state":"todo","reason":null,"expected_sequence":8,"actor":` + placeActor + `}`,
			map[string]any{"key": "DSP-1", "status": "backlog", "priority": 2, "last_seq": 8}, "todo",
			"DSP-1: status backlog -> todo; priority -> P2"},
		{"close", []string{"--title", "Done right", "--status", "done", "--reason", "Shipped"}, "in_progress",
			`{"title":"Done right","actor":` + placeActor + `}`,
			`{"state":"done","reason":"Shipped","expected_sequence":null,"actor":` + placeActor + `}`,
			map[string]any{"key": "DSP-1", "status": "in_progress", "title": "Done right", "last_seq": 8}, "done",
			"DSP-1: " + statedClose + `; status in_progress -> done; title "Done right"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
				"read-issue":   {issueRead(tc.before, nil)},
				"update-issue": {cmdtest.JSON(tc.answer)},
				"set-state":    {stateAnswer(tc.status, entry("DSP-1", tc.status, nil))},
			}}
			if err := runLeaf(t, x, append([]string{"issue", "update", "DSP-1"}, tc.args...)...); err != nil {
				t.Fatal(err)
			}
			requireNames(t, x, "read-issue", "update-issue", "set-state")
			requireCall(t, x, 1, "update-issue", nil, tc.update)
			requireCall(t, x, 2, "set-state", nil, tc.state)
			if text := printedText(t, x); text != tc.want {
				t.Fatalf("text %q\nwant %q", text, tc.want)
			}
		})
	}
}

func TestIssueUpdateIncludeChildrenNamesEachIssueItMoved(t *testing.T) {
	children := []any{map[string]any{"key": "DSP-2", "title": "child", "status": "todo"}}
	rows := []any{entry("DSP-1", "in_progress", nil), entry("DSP-2", "todo", "DSP-1"), entry("DSP-3", "backlog", "DSP-2")}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"read-issue": {issueRead("in_progress", map[string]any{"children": children})},
		"list-issue": {cmdtest.JSON(map[string]any{"items": rows, "total": 3, "limit": 200, "offset": 0})},
		"set-state":  {stateAnswer("done", entry("DSP-3", "done", "DSP-2"), entry("DSP-2", "done", "DSP-1"), entry("DSP-1", "done", nil))},
	}}
	if err := runLeaf(t, x, "issue", "update", "DSP-1", "--status", "done", "--reason", "All shipped", "--include-children"); err != nil {
		t.Fatal(err)
	}
	requireNames(t, x, "read-issue", "list-issue", "set-state")
	requireCall(t, x, 0, "read-issue", readChildrenQuery, "")
	requireCall(t, x, 1, "list-issue", url.Values{"project": {"DSP"}, "limit": {"200"}, "offset": {"0"}}, "")
	requireCall(t, x, 2, "set-state", nil, `{"state":"done","reason":"All shipped","expected_sequence":null,"include_children":true,"actor":`+placeActor+`}`)
	want := "DSP-3: status backlog -> done\nDSP-2: status todo -> done\nDSP-1: " + statedClose + "; status in_progress -> done"
	if text := printedText(t, x); text != want {
		t.Fatalf("text %q\nwant %q", text, want)
	}
}

func TestIssueUpdateIncludeChildrenRefusesAListWithNoTotal(t *testing.T) {
	children := []any{map[string]any{"key": "DSP-2", "title": "child", "status": "todo"}}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"read-issue": {issueRead("in_progress", map[string]any{"children": children})},
		"list-issue": {cmdtest.JSON(map[string]any{"items": []any{entry("DSP-1", "in_progress", nil)}, "limit": 200, "offset": 0})},
	}}
	err := runLeaf(t, x, "issue", "update", "DSP-1", "--status", "done", "--reason", "All shipped", "--include-children")
	requireFailure(t, err, "INVALID_LIST", "Dispatch returned an invalid list.")
	requireNames(t, x, "read-issue", "list-issue")
}

func TestIssueUpdateUnlinkChildrenNamesTheUnlinkedAndTheReopened(t *testing.T) {
	children := []any{map[string]any{"key": "DSP-2", "title": "child", "status": "in_progress"}}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"read-issue": {issueRead("backlog", map[string]any{"children": children, "parent": "DSP-0"})},
		"set-state":  {stateAnswer("todo", entry("DSP-0", "in_progress", nil), entry("DSP-2", "in_progress", nil), entry("DSP-1", "todo", "DSP-0"))},
	}}
	if err := runLeaf(t, x, "issue", "update", "DSP-1", "--status", "todo", "--unlink-children"); err != nil {
		t.Fatal(err)
	}
	requireNames(t, x, "read-issue", "set-state")
	requireCall(t, x, 0, "read-issue", readChildrenQuery, "")
	requireCall(t, x, 1, "set-state", nil, `{"state":"todo","reason":null,"expected_sequence":null,"unlink_children":true,"actor":`+placeActor+`}`)
	want := "DSP-0: status -> in_progress\nDSP-2: unlinked from DSP-1\nDSP-1: status backlog -> todo"
	if text := printedText(t, x); text != want {
		t.Fatalf("text %q\nwant %q", text, want)
	}
}

func TestIssueUpdateFoldIsOneFieldWrite(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"read-issue":   {issueRead("todo", nil)},
		"update-issue": {cmdtest.JSON(map[string]any{"key": "DSP-1", "status": "done", "last_seq": 8})},
	}}
	if err := runLeaf(t, x, "issue", "update", "DSP-1", "--status", "done", "--folded-into", "DSP-9", "--reason", "Same work", "--expected-sequence", "7"); err != nil {
		t.Fatal(err)
	}
	requireNames(t, x, "read-issue", "update-issue")
	requireCall(t, x, 1, "update-issue", nil, `{"status":"done","folded_into":"DSP-9","fold_reason":"Same work","expected_sequence":7,"actor":`+placeActor+`}`)
	if text, want := printedText(t, x), "DSP-1: status todo -> done; folded into dispatch://DSP-9"; text != want {
		t.Fatalf("text %q\nwant %q", text, want)
	}
}

func TestIssueUpdateFoldWithUnknownOutcomeSaysHowToRecover(t *testing.T) {
	lost := &dispatchclient.Error{Problem: dispatchwire.Problem{Code: "NETWORK", Detail: "the connection closed"}, Outcome: dispatchclient.Unknown, Sent: true}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"read-issue": {issueRead("todo", nil)}, "update-issue": {{Err: lost}}}}
	err := runLeaf(t, x, "issue", "update", "DSP-1", "--status", "done", "--folded-into", "DSP-9", "--reason", "Same work", "--expected-sequence", "7")
	var remote *dispatchclient.Error
	want := "the connection closed; the fold may already have taken effect. To recover the answer, repeat the same fold with --expected-sequence 7"
	if !errors.As(err, &remote) || remote.Problem.Detail != want || remote.Outcome != dispatchclient.Unknown {
		t.Fatalf("error = %#v, want detail %q", err, want)
	}
}

func TestIssueUpdateEndedSendsOnlyTheClose(t *testing.T) {
	for _, tc := range []struct{ outcome, reason, told string }{
		{"closed", "Superseded", "closed as cancelled: Dispatch recorded the reason on the cancelled close, recorded no pass, and kept the check results"},
		{"closed", "", "closed as verified: nothing blocked a verified close, so Dispatch recorded a verified close and kept the reason on the close request"},
		{"already_closed", "Superseded", "was already closed, so this close changed nothing"},
	} {
		t.Run(tc.outcome+tc.reason, func(t *testing.T) {
			x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
				"close-issue": {cmdtest.JSON(map[string]any{"request_id": "req-1", "outcome": tc.outcome, "reason": tc.reason, "revision": 8})},
			}}
			if err := runLeaf(t, x, "issue", "update", "DSP-1", "--status", "done", "--ended", "--reason", "Superseded", "--expected-sequence", "7"); err != nil {
				t.Fatal(err)
			}
			requireNames(t, x, "close-issue")
			sent, _ := json.Marshal(x.Calls[0].In.Body)
			var body map[string]any
			if err := json.Unmarshal(sent, &body); err != nil || len(body) != 3 || body["expected_revision"] != float64(7) || body["reason"] != "Superseded" {
				t.Fatalf("close body = %s", sent)
			}
			if _, err := uuid.Parse(body["request_id"].(string)); err != nil {
				t.Fatalf("request_id %v is not a UUID", body["request_id"])
			}
			if text, want := printedText(t, x), "DSP-1 "+tc.told+" (request req-1, revision 8)."; text != want {
				t.Fatalf("text %q\nwant %q", text, want)
			}
		})
	}
}

func TestIssueUpdateEndedRefusalSaysTheIssueWasNotClosed(t *testing.T) {
	refusal := &dispatchclient.Error{Problem: dispatchwire.Problem{Status: 409, Code: "CLOSE_REVISION_STALE", Detail: "the issue is at revision 9"}, Outcome: dispatchclient.NotApplied, Sent: true}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"close-issue": {{Err: refusal}}}}
	err := runLeaf(t, x, "issue", "update", "DSP-1", "--status", "done", "--ended", "--reason", "Superseded", "--expected-sequence", "7")
	var remote *dispatchclient.Error
	if !errors.As(err, &remote) || remote.Problem.Detail != "the issue is at revision 9; DSP-1 was not closed" {
		t.Fatalf("error = %#v", err)
	}
}

func TestIssueUpdateNeedsChangesOnlyTheNamedLinks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		body   string
		answer map[string]any
		want   string
	}{
		{"add", []string{"--needs", "DSP-2", "--needs", "DSP-3", "--needs", "DSP-2"}, `{"needs_add":["DSP-2","DSP-3"],"actor":` + placeActor + `}`,
			map[string]any{"key": "DSP-1", "needs": []string{"DSP-2", "DSP-3", "DSP-4"}, "needs_change": map[string]any{"added": []string{"DSP-3"}, "removed": []string{}}},
			"DSP-1: blocked by DSP-2, DSP-3, DSP-4; added DSP-3; already blocked by DSP-2"},
		{"remove", []string{"--remove-needs", "DSP-5", "--remove-needs", "DSP-2"}, `{"needs_remove":["DSP-5","DSP-2"],"actor":` + placeActor + `}`,
			map[string]any{"key": "DSP-1", "blocked_by": []string{}, "needs_change": map[string]any{"added": []string{}, "removed": []string{"DSP-2"}}},
			"DSP-1: blocked by none; removed DSP-2; not blocked by DSP-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"update-issue": {cmdtest.JSON(tc.answer)}}}
			if err := runLeaf(t, x, append([]string{"issue", "update", "DSP-1"}, tc.args...)...); err != nil {
				t.Fatal(err)
			}
			requireNames(t, x, "update-issue")
			requireCall(t, x, 0, "update-issue", nil, tc.body)
			if text := printedText(t, x); text != tc.want {
				t.Fatalf("text %q\nwant %q", text, tc.want)
			}
		})
	}
}

func TestIssueUpdateNeedsFromAnOlderServer(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"update-issue": {cmdtest.JSON(map[string]any{"key": "DSP-1", "blocked_by": []string{}})}}}
	err := runLeaf(t, x, "issue", "update", "DSP-1", "--needs", "DSP-2")
	requireFailure(t, err, "SERVER_TOO_OLD", "Dispatch answered DSP-1 without needs_change: this Dispatch server is older than dispatch issue update --needs and did not take needs_add, so the links of DSP-1 did not change; upgrade the server")
}

func TestIssueUpdateNeedsGoAlone(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--needs", "DSP-2", "--title", "T"}, "--needs goes alone: it changes only the blocked-by links it names, so send --title in a call of its own"},
		{[]string{"--remove-needs", "DSP-2", "--needs", "DSP-3"}, "--needs goes alone: it changes only the blocked-by links it names, so send --remove-needs in a call of its own"},
		{[]string{"--remove-needs", "DSP-2", "--status", "todo"}, "--remove-needs goes alone: it changes only the blocked-by links it names, so send --status in a call of its own"},
	} {
		x := &cmdtest.Exec{Place: place}
		requireUsageWithoutCall(t, x, runLeaf(t, x, append([]string{"issue", "update", "DSP-1"}, tc.args...)...), tc.want)
	}
}

func reasonOf(t *testing.T, units int) string {
	t.Helper()
	block := "Closing note 😀 with détails, a table | a | b | and a list:\n- one 𝄞\n- two\n\n"
	var text strings.Builder
	for len(utf16.Encode([]rune(text.String())))+len(utf16.Encode([]rune(block))) < units {
		text.WriteString(block)
	}
	for len(utf16.Encode([]rune(text.String()))) < units {
		text.WriteString("a")
	}
	reason := text.String()
	if got := len(utf16.Encode([]rune(reason))); got != units || !strings.Contains(reason, "😀") || strings.Count(reason, "\n\n") < 100 {
		t.Fatalf("reason holds %d UTF-16 units, want %d", got, units)
	}
	return reason
}

func TestIssueUpdateReasonLimitIn16BitUnits(t *testing.T) {
	fits := reasonOf(t, 32000)
	x := &cmdtest.Exec{Place: place, Files: map[string][]byte{"note.md": []byte(fits)}, Replies: map[string][]cmdtest.Reply{
		"read-issue": {issueRead("in_progress", nil)},
		"set-state":  {stateAnswer("done", entry("DSP-1", "done", nil))},
	}}
	if err := runLeaf(t, x, "issue", "update", "DSP-1", "--status", "done", "--reason-file", "note.md"); err != nil {
		t.Fatal(err)
	}
	requireNames(t, x, "read-issue", "set-state")
	if sent, _ := json.Marshal(x.Calls[1].In.Body); !strings.Contains(string(sent), `"reason":`+string(cmdtest.JSON(fits).Body)) {
		t.Fatal("set-state did not send the whole reason")
	}
	over := fits + "😀"
	for _, args := range [][]string{{"--reason-file", "note.md"}, {"--reason", over}} {
		x := &cmdtest.Exec{Place: place, Files: map[string][]byte{"note.md": []byte(over)}}
		err := runLeaf(t, x, append([]string{"issue", "update", "DSP-1", "--status", "done"}, args...)...)
		requireUsageWithoutCall(t, x, err, "--reason holds 32002 UTF-16 units; give at most 32,000")
	}
	x = &cmdtest.Exec{Place: place}
	requireUsageWithoutCall(t, x, runLeaf(t, x, "issue", "update", "DSP-1", "--status", "done", "--reason", fits+"a"), "--reason holds 32001 UTF-16 units; give at most 32,000")
}

func TestIssueUpdateRefusesBrokenInputBeforeAnyStep(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"nothing", nil, "Issue update requires at least one field besides issue: status, title, labels, labels_add, priority, assignee, external_links, remove_external_link, route, parent, advances, components, repo, due_date, before, or after."},
		{"done without reason", []string{"--status", "done"}, "status done requires a nonblank reason. An ordinary close sends it in the same write as the state; a fold records it on the event; an ended close sends it as the reason of Dispatch's close request."},
		{"blank reason", []string{"--status", "done", "--reason", " \t"}, "status done requires a nonblank reason."},
		{"reason without done", []string{"--status", "todo", "--reason", "R"}, "reason goes only with status done: it is the note posted on the issue as it closes, and status todo closes nothing. Drop reason, or set status done to close the issue."},
		{"reason alone", []string{"--reason", "R"}, "reason goes only with status done: it is the note posted on the issue as it closes, and an update without status done closes nothing."},
		{"fold without done", []string{"--folded-into", "DSP-9", "--expected-sequence", "3"}, "folded_into goes only with status done."},
		{"fold without sequence", []string{"--status", "done", "--reason", "R", "--folded-into", "DSP-9"}, "A fold or an ended close requires --expected-sequence. Before the first attempt"},
		{"ended with a field", []string{"--status", "done", "--reason", "R", "--ended", "--expected-sequence", "3", "--title", "T"}, "ended goes with status done, reason and expected_sequence alone, and without folded_into: an ended close sends one close request"},
		{"ended without visible reason", []string{"--status", "done", "--reason", "\u200b", "--ended", "--expected-sequence", "3"}, "an ended close's reason needs a visible character"},
		{"labels with labels add", []string{"--label", "a", "--labels-add", "b"}, "labels_add goes without labels. Use labels_add to keep existing labels or labels to replace the full set."},
		{"remove link with links", []string{"--remove-external-link", "https://example.com/a", "--external-link", "https://example.com/b"}, "remove_external_link goes without external_links, reason and status done. Remove the link in a separate call."},
		{"option without status", []string{"--include-children"}, "status is required with include_children. Add status, or drop include_children."},
		{"both options", []string{"--status", "todo", "--include-children", "--unlink-children"}, "include_children does not go with unlink_children. The open children move with the issue or leave it, so name one of the two."},
		{"option with a field", []string{"--status", "todo", "--unlink-children", "--title", "T"}, "With unlink_children, give status alone, with reason when the status is done or expected_sequence when it is not. This call also names title. Send those fields in a call of their own."},
		{"unknown status", []string{"--status", "closed"}, `--status "closed" is not a status`},
		{"retired blocked-by", []string{"--blocked-by", "DSP-2"}, "--blocked-by is retired: add a link with dispatch issue update KEY --needs KEY2 and remove one with dispatch issue update KEY --remove-needs KEY2"},
		{"no operand", nil, "dispatch issue update takes one operand, KEY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Place: place}
			args := append([]string{"issue", "update", "DSP-1"}, tc.args...)
			if tc.name == "no operand" {
				args = []string{"issue", "update", "--title", "T"}
			}
			requireUsageWithoutCall(t, x, runLeaf(t, x, args...), tc.want)
		})
	}
}

func TestIssueUpdateRefusesAfterTheReadWithoutWriting(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		read map[string]any
		code string
		want string
	}{
		{"advances on an old server", []string{"--advance", "P-1"}, map[string]any{"advances_revision": nil}, "SERVER_TOO_OLD",
			"Dispatch read DSP-1 without its advances: this Dispatch server predates priorities, so nothing was sent; upgrade the server"},
		{"link not linked", []string{"--remove-external-link", "https://example.com/z"}, nil, "EXTERNAL_LINK_NOT_LINKED",
			"https://example.com/z is not linked from DSP-1. Nothing was sent."},
		{"no last_seq", []string{"--remove-external-link", "https://example.com/z"}, map[string]any{"last_seq": 0, "external_links": []any{map[string]any{"url": "https://example.com/z"}}}, "ISSUE_SEQUENCE_MISSING",
			"Dispatch read DSP-1 without a valid last_seq. Nothing was sent. Upgrade the server or use --expected-sequence from your own read."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := issueRead("todo", tc.read)
			if tc.name == "advances on an old server" {
				var members map[string]any
				_ = json.Unmarshal(read.Body, &members)
				delete(members, "advances_revision")
				read = cmdtest.JSON(members)
			}
			x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"read-issue": {read}}}
			requireFailure(t, runLeaf(t, x, append([]string{"issue", "update", "DSP-1"}, tc.args...)...), tc.code, tc.want)
			requireNames(t, x, "read-issue")
		})
	}
}

func TestIssueUpdateRemoveLinkFencesOnTheReadSequence(t *testing.T) {
	links := []any{map[string]any{"url": "https://example.com/a"}, map[string]any{"url": "https://example.com/z", "kind": "other"}}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"read-issue":   {issueRead("todo", map[string]any{"external_links": links})},
		"update-issue": {cmdtest.JSON(map[string]any{"key": "DSP-1", "status": "todo", "external_links": links[:1]})},
	}}
	if err := runLeaf(t, x, "issue", "update", "DSP-1", "--remove-external-link", "https://example.com/z"); err != nil {
		t.Fatal(err)
	}
	requireCall(t, x, 1, "update-issue", nil, `{"external_links":[{"url":"https://example.com/a"}],"expected_sequence":7,"actor":`+placeActor+`}`)
	if text, want := printedText(t, x), "DSP-1: unlinked https://example.com/z (1 link)"; text != want {
		t.Fatalf("text %q\nwant %q", text, want)
	}
}

func TestIssueUpdateLabelLimitsExemptTheIssuesOwnRepoLabel(t *testing.T) {
	long := strings.Repeat("l", 41)
	own := map[string]any{"external_links": []any{map[string]any{"url": "https://github.com/Acme/Site/issues/4"}}, "labels": []string{"repo:acme/site"}}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"read-issue": {issueRead("todo", own)}}}
	err := runLeaf(t, x, "issue", "update", "DSP-1", "--label", "repo:Acme/Site", "--label", " ", "--label", long)
	requireNames(t, x, "read-issue")
	for _, want := range []string{"--label[1] must not be blank", "--label[2] is 1 characters over the 40-character limit (41/40)"} {
		if !strings.Contains(usageText(err), want) {
			t.Fatalf("error %v lacks %q", err, want)
		}
	}
	if strings.Contains(usageText(err), "--label[0]") {
		t.Fatalf("the issue's own repo label was checked: %v", err)
	}
	labels := []string{"repo:acme/site"}
	for i := range 20 {
		labels = append(labels, "--label", "l"+strings.Repeat("x", i))
	}
	x = &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"read-issue":   {issueRead("todo", own)},
		"update-issue": {cmdtest.JSON(map[string]any{"key": "DSP-1", "status": "todo", "labels": []string{"repo:acme/site"}})},
	}}
	if err := runLeaf(t, x, append([]string{"issue", "update", "DSP-1", "--label"}, labels...)...); err != nil {
		t.Fatalf("20 labels besides the own repo label: %v", err)
	}
	x = &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"read-issue": {issueRead("todo", nil)}}}
	err = runLeaf(t, x, append([]string{"issue", "update", "DSP-1", "--label"}, labels...)...)
	if !strings.Contains(usageText(err), "--label has 21 items; the limit is 20") {
		t.Fatalf("error = %v", err)
	}
}

func usageText(err error) string {
	var usage *clikit.CommandError
	if !errors.As(err, &usage) || usage.Exit != 2 {
		return ""
	}
	return usage.Problem.Detail + " " + strings.Join(usage.Problem.Problems, " ")
}

func TestIssueUpdateAdvancesRevisionRefusalNamesTheRevision(t *testing.T) {
	refusal := &dispatchclient.Error{Problem: dispatchwire.Problem{Status: 409, Code: "ADVANCES_REVISION", Detail: "advances changed since revision 3; the issue is at revision 5"}, Outcome: dispatchclient.NotApplied, Sent: true}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"read-issue": {issueRead("todo", nil)}, "update-issue": {{Err: refusal}}}}
	err := runLeaf(t, x, "issue", "update", "DSP-1", "--advance", "P-1", "--advances-revision", "3")
	var remote *dispatchclient.Error
	want := "advances changed since revision 3; the issue is at revision 5; read the issue with dispatch read DSP-1, then send the whole set you mean with --advances-revision 5"
	if !errors.As(err, &remote) || remote.Problem.Detail != want {
		t.Fatalf("error = %#v\nwant detail %q", err, want)
	}
	if refusal.Problem.Detail != "advances changed since revision 3; the issue is at revision 5" {
		t.Fatal("the clause changed the server's error in place")
	}
}

func TestIssueUpdateDryRunPrintsTheArguments(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--priority", "1", "--clear-parent", "--status", "todo"}, `{"issue":"DSP-1","parent":null,"priority":1,"status":"todo"}`},
		{[]string{"--needs", "DSP-2"}, `{"issue":"DSP-1","needs_add":["DSP-2"]}`},
	} {
		x := &cmdtest.Exec{Place: place, Dry: true}
		if err := runLeaf(t, x, append([]string{"issue", "update", "DSP-1"}, tc.args...)...); err != nil {
			t.Fatal(err)
		}
		requireNames(t, x)
		if len(x.Printed) != 1 || compactJSON(t, x.Printed[0].Body) != tc.want {
			t.Fatalf("printed %+v, want %s", x.Printed, tc.want)
		}
	}
}

func TestIssueUpdateDryRunReadsTheIssueForLabelsPastALimit(t *testing.T) {
	long := strings.Repeat("l", 41)
	x := &cmdtest.Exec{Place: place, Dry: true, Replies: map[string][]cmdtest.Reply{"read-issue": {issueRead("todo", nil)}}}
	err := runLeaf(t, x, "issue", "update", "DSP-1", "--label", long)
	requireNames(t, x, "read-issue")
	if !strings.Contains(usageText(err), "--label[0] is 1 characters over the 40-character limit (41/40)") || len(x.Printed) != 0 {
		t.Fatalf("error = %v, printed %+v", err, x.Printed)
	}
	unread := &dispatchclient.Error{Problem: dispatchwire.Problem{Status: 404, Code: "ISSUE_NOT_FOUND", Detail: "no issue DSP-1"}, Outcome: dispatchclient.NotApplied}
	x = &cmdtest.Exec{Place: place, Dry: true, Replies: map[string][]cmdtest.Reply{"read-issue": {{Err: unread}}}}
	if err := runLeaf(t, x, "issue", "update", "DSP-1", "--label", "repo:"+strings.Repeat("r", 20)+"/"+strings.Repeat("s", 20)); err != nil {
		t.Fatalf("a label that fits as the own repo label: %v", err)
	}
	if len(x.Warnings) != 1 || !strings.HasPrefix(x.Warnings[0], "dispatch: warning: the dry run could not read DSP-1: ") ||
		!strings.HasSuffix(x.Warnings[0], " is the issue's own repository label.") {
		t.Fatalf("warnings %q", x.Warnings)
	}
}
