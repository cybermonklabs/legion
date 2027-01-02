package goingapi

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func testCatalogue(t *testing.T) Catalogue {
	t.Helper()
	patch := Operation{
		Name: "PATCH /api/v2/issues/{key}", Method: http.MethodPatch, Pattern: "/api/v2/issues/{key}", Group: "issues",
		Body: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
			`"status":{"type":"string","enum":["todo","done"]},"priority":{"type":["integer","null"],"minimum":0,"maximum":3},` +
			`"labels":{"type":"array","items":{"$ref":"#/components/schemas/Label"},"maxItems":2}}}`),
		BodyRequired: true,
	}
	state := Operation{
		Name: "PUT /api/v2/asks/{id}/state state=answered", Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/state",
		Group: "asks", Picks: map[string]any{"state": "answered"}, Needs: []string{"expected_edited_at"},
		Body: json.RawMessage(`{"type":"object","required":["state"],"properties":{"state":{"type":"string"},` +
			`"expected_edited_at":{"type":["string","null"]}}}`),
	}
	resolve := Operation{
		Name: "PUT /api/v2/comments/{id}/state state=resolved", Method: http.MethodPut, Pattern: "/api/v2/comments/{id}/state",
		Group: "comments", Picks: map[string]any{"state": "resolved"},
		Body: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"note":{"type":"string"}}}`),
	}
	read := Operation{
		Name: "GET /api/v2/artifacts/{id}", Method: http.MethodGet, Pattern: "/api/v2/artifacts/{id}", Group: "artifacts",
		Query: []Parameter{{Name: "include"}}, QueryDefaults: map[string]string{"include": "text"},
	}
	comment := Operation{
		Name: "POST /api/v2/issues/{key}/comments", Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/comments",
		Group: "comments", Body: json.RawMessage(`{"$ref":"#/components/schemas/Comment"}`), BodyRequired: true,
	}
	mark := Operation{
		Name: "POST /api/v2/marks", Method: http.MethodPost, Pattern: "/api/v2/marks", Group: "marks",
		Body: json.RawMessage(`{"oneOf":[{"allOf":[{"$ref":"#/components/schemas/IssueMark"},` +
			`{"type":"object","required":["kind"],"properties":{"kind":{"const":"issue"}}}]}]}`),
		BodyRequired: true,
	}
	catalogue, err := New([]Operation{patch, state, resolve, read, comment, mark}, nil, map[string]json.RawMessage{
		"Label":   json.RawMessage(`{"type":"string","minLength":1}`),
		"Comment": json.RawMessage(`{"type":"object","properties":{"body":{"type":"string"},"meta":{"type":"object"}}}`),
		"IssueMark": json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"},` +
			`"note":{"type":["object","null"],"properties":{"text":{"type":"string"}}}}}`),
	})
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	return catalogue
}

func call(t *testing.T, raw string) Call {
	t.Helper()
	parsed, err := ParseCall(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return parsed
}

func TestACallIsCheckedAgainstTheSchemaItsRouteDeclares(t *testing.T) {
	t.Parallel()
	catalogue := testCatalogue(t)
	for _, tc := range []struct {
		name, call, refused string
	}{
		{"a body the schema takes", `{"method":"patch","path":"/api/v2/issues/DEMO-1","body":{"status":"done","priority":2,"labels":["bug"]}}`, ""},
		{"a null the schema allows", `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"priority":null}}`, ""},
		{"a value outside the enum", `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"status":"gone"}}`, "body.status must be one of"},
		{"a number past its bound", `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"priority":9}}`, "body.priority is at most 3"},
		{"a fraction where a whole number goes", `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"priority":1.5}}`, "body.priority must be integer or null"},
		{"a member the route does not take", `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"owner":"x"}}`, "body.owner is no member this route takes"},
		{"a referenced schema", `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"labels":[""]}}`, "body.labels[0] holds at least 1 characters"},
		{"too many items", `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"labels":["a","b","c"]}}`, "body.labels holds at most 2 items"},
		{"a path no route serves", `{"method":"PATCH","path":"/api/v2/projects/DEMO","body":{}}`, "is no operation of this Dispatch"},
		{"an arm the body does not pick", `{"method":"PUT","path":"/api/v2/asks/A1/state","body":{"state":"declined"}}`, "is no operation of this Dispatch"},
		{"an arm without the member it needs", `{"method":"PUT","path":"/api/v2/asks/A1/state","body":{"state":"answered"}}`, "body.expected_edited_at is required"},
		{"an arm with its null", `{"method":"PUT","path":"/api/v2/asks/A1/state","body":{"state":"answered","expected_edited_at":null}}`, ""},
		{"an arm whose schema leaves out the member it picks", `{"method":"PUT","path":"/api/v2/comments/C1/state","body":{"state":"resolved","note":"done"}}`, ""},
		{"an arm with a member its schema refuses", `{"method":"PUT","path":"/api/v2/comments/C1/state","body":{"state":"resolved","owner":"x"}}`, "body.owner is no member this route takes"},
		{"an open body with its own member", `{"method":"POST","path":"/api/v2/issues/DEMO-1/comments","body":{"body":"Late."}}`, ""},
		{"an open body with a member it does not name", `{"method":"POST","path":"/api/v2/issues/DEMO-1/comments","body":{"words":"Late."}}`, "body.words is no member this route takes"},
		{"a free-form member", `{"method":"POST","path":"/api/v2/issues/DEMO-1/comments","body":{"body":"Late.","meta":{"any":1}}}`, ""},
		{"members from each part of a composed body", `{"method":"POST","path":"/api/v2/marks","body":{"kind":"issue","key":"DEMO-1","note":{"text":"x"}}}`, ""},
		{"a member no part of a composed body names", `{"method":"POST","path":"/api/v2/marks","body":{"kind":"issue","key":"DEMO-1","colour":"red"}}`, "body.colour is no member this route takes"},
		{"a nested member its schema does not name", `{"method":"POST","path":"/api/v2/marks","body":{"kind":"issue","note":{"size":3}}}`, "body.note.size is no member this route takes"},
		{"a read with a body", `{"method":"GET","path":"/api/v2/artifacts/X","body":{"a":1}}`, "is a read and takes no body"},
		{"a query key the route does not declare", `{"method":"GET","path":"/api/v2/artifacts/X","query":{"limit":"3"}}`, "takes no query key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := catalogue.Resolve(call(t, tc.call))
			switch {
			case tc.refused == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.refused != "" && err == nil:
				t.Fatalf("took the call, want a refusal naming %q", tc.refused)
			case tc.refused != "" && !strings.Contains(err.Error(), tc.refused):
				t.Fatalf("refused as %q, want %q", err, tc.refused)
			}
		})
	}
}

func TestACallKeepsItsNumbersAndSendsTheDeclaredQuery(t *testing.T) {
	t.Parallel()
	catalogue := testCatalogue(t)
	read := call(t, `{"method":"GET","path":"/api/v2/artifacts/X"}`)
	operation, values, err := catalogue.Resolve(read)
	if err != nil || values["id"] != "X" {
		t.Fatalf("resolve the read: %v, values %v", err, values)
	}
	if got := read.Target(operation); got != "/api/v2/artifacts/X?include=text" {
		t.Errorf("the read sends %s, want its default query", got)
	}
	read.Query = map[string]QueryValues{"include": {"blocks"}, "stray": {"1"}}
	if got := read.Target(operation); got != "/api/v2/artifacts/X?include=blocks" {
		t.Errorf("the read sends %s, want its own value over the default and no undeclared key", got)
	}
	big := call(t, `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"priority":12345678901234567890}}`)
	raw, err := big.Raw()
	if err != nil || !strings.Contains(string(raw), "12345678901234567890") {
		t.Fatalf("the stored call %s rounds its number", raw)
	}
	if _, err := ParseCall(json.RawMessage(`{"method":"GET","path":"/api/v2/artifacts/X?include=text"}`)); err == nil {
		t.Error("a path that carries its own query was taken")
	}
	if _, err := ParseCall(json.RawMessage(`{"method":"GET","path":"/api/v2/artifacts/X","headers":{}}`)); err == nil {
		t.Error("a call with a member the tool does not take was taken")
	}
}

func TestAQueryKeyWhoseSchemaTakesAListSendsEachValueAndAnyOtherKeyOne(t *testing.T) {
	t.Parallel()
	states := Operation{
		Name: "GET /api/v2/agents/states", Method: http.MethodGet, Pattern: "/api/v2/agents/states", Group: "agents",
		Query: []Parameter{
			{Name: "id", Schema: json.RawMessage(`{"type":"array","items":{"type":"string"}}`)},
			{Name: "limit", Schema: json.RawMessage(`{"type":"integer","minimum":1}`)},
		},
	}
	catalogue, err := New([]Operation{states}, nil, nil)
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	read := call(t, `{"method":"GET","path":"/api/v2/agents/states","query":{"id":["session-b","session-a"],"limit":"5"}}`)
	if !slices.Equal(read.Query["id"], QueryValues{"session-b", "session-a"}) || !slices.Equal(read.Query["limit"], QueryValues{"5"}) {
		t.Fatalf("the call reads its query as %v, want each id in order and one limit", read.Query)
	}
	operation, _, err := catalogue.Resolve(read)
	if err != nil {
		t.Fatalf("a read of two ids of a key that takes a list was refused: %v", err)
	}
	if got := read.Target(operation); got != "/api/v2/agents/states?id=session-b&id=session-a&limit=5" {
		t.Errorf("the read sends %s, want each id in order and the limit", got)
	}
	raw, err := read.Raw()
	if err != nil || !strings.Contains(string(raw), `"id":["session-b","session-a"]`) || !strings.Contains(string(raw), `"limit":"5"`) {
		t.Errorf("the stored call is %s (%v), want the ids as a list and the one limit as a string", raw, err)
	}
	if again, err := ParseCall(raw); err != nil || again.Target(operation) != read.Target(operation) {
		t.Errorf("the stored call reads back as %v (%v), want the call it stored", again, err)
	}
	shown := catalogue.Values(operation, read, nil, nil)
	at := slices.IndexFunc(shown, func(value Value) bool { return value.Name == "id" })
	if at < 0 || string(shown[at].Value) != `["session-b","session-a"]` {
		t.Errorf("the row shows the ids as %v, want both of them", shown)
	}
	twice := call(t, `{"method":"GET","path":"/api/v2/agents/states","query":{"limit":["5","6"]}}`)
	if _, _, err := catalogue.Resolve(twice); err == nil || !strings.Contains(err.Error(), `takes one value of the query key "limit"`) {
		t.Errorf("a key that takes one value, sent twice, was resolved with %v, want a refusal", err)
	}
	if _, _, err := catalogue.Resolve(call(t, `{"method":"GET","path":"/api/v2/agents/states","query":{"id":[]}}`)); err == nil {
		t.Error("a key sent with no value was resolved")
	}
	for _, bad := range []string{`{"method":"GET","path":"/x","query":{"id":3}}`, `{"method":"GET","path":"/x","query":{"id":[3]}}`, `{"method":"GET","path":"/x","query":{"id":null}}`} {
		if _, err := ParseCall(json.RawMessage(bad)); err == nil {
			t.Errorf("the call %s was read, want a query value of a string or a list of strings", bad)
		}
	}
}

func TestAWriteWaitsForThePersonUnlessItsRouteSaysOtherwise(t *testing.T) {
	t.Parallel()
	write := Operation{Name: "POST /api/v2/widgets", Method: http.MethodPost, Pattern: "/api/v2/widgets"}
	for _, tc := range []struct {
		name  string
		edit  func(*Operation)
		waits string
	}{
		{"a write whose route says nothing", func(*Operation) {}, "its route does not say"},
		{"a write whose route says it may run", func(o *Operation) { o.Auto = true }, ""},
		{"a broadcast whose route says nothing", func(o *Operation) { o.Own = OwnBroadcast }, "a broadcast is the person's own act"},
		{"a read", func(o *Operation) { o.Method = http.MethodGet }, ""},
	} {
		operation := write
		tc.edit(&operation)
		if got := operation.Waits(); tc.waits == "" && got != "" || tc.waits != "" && !strings.Contains(got, tc.waits) {
			t.Errorf("%s waits for %q, want %q", tc.name, got, tc.waits)
		}
	}
	for _, own := range []Own{OwnReview, OwnApproval, OwnAnswer, OwnAccess, OwnBroadcast} {
		operation := write
		operation.Own, operation.Auto = own, true
		if _, err := New([]Operation{operation}, nil, nil); err == nil || !strings.Contains(err.Error(), "waits for the person") {
			t.Errorf("a catalogue took %s declared to run in Auto-review: %v", own, err)
		}
	}
	unkept := write
	unkept.Auto = true
	if _, err := New([]Operation{unkept}, nil, nil); err == nil || !strings.Contains(err.Error(), "checks again inside the write") {
		t.Errorf("a catalogue took a write declared to run in Auto-review that keeps no issue change: %v", err)
	}
	unkept.Kept = KeptFields
	if _, err := New([]Operation{unkept}, nil, nil); err != nil {
		t.Errorf("a catalogue refused a kept issue change declared to run in Auto-review: %v", err)
	}
	operation := write
	operation.Own = "gossip"
	if _, err := New([]Operation{operation}, nil, nil); err == nil {
		t.Error("a catalogue took an act of the person's own that the bar does not know")
	}
}

func TestAKeptIssueChangeNamesNoUndoOrSinceReadOfItsOwn(t *testing.T) {
	t.Parallel()
	write := Operation{Name: "PATCH /api/v2/issues/{key}", Method: http.MethodPatch, Pattern: "/api/v2/issues/{key}", Kept: KeptFields}
	if _, err := New([]Operation{write}, nil, nil); err != nil {
		t.Fatalf("a catalogue refused a kept issue change: %v", err)
	}
	for name, edit := range map[string]func(*Operation){
		"an Undo":         func(o *Operation) { o.Undo = Undo{Method: http.MethodPatch, Pattern: o.Pattern} },
		"a Since read":    func(o *Operation) { o.Since = Since{Read: "GET /api/v2/issues/{key}"} },
		"an unknown kept": func(o *Operation) { o.Kept = "rumour" },
	} {
		operation := write
		edit(&operation)
		if _, err := New([]Operation{operation}, nil, nil); err == nil {
			t.Errorf("a catalogue took a kept issue change with %s", name)
		}
	}
}

func TestAWriteTakesIfMatchOnlyFromTheReadItsSinceNames(t *testing.T) {
	t.Parallel()
	read := Operation{Name: "GET /api/v2/comments/{id}/body", Method: http.MethodGet, Pattern: "/api/v2/comments/{id}/body"}
	write := Operation{
		Name: "PUT /api/v2/comments/{id}/body", Method: http.MethodPut, Pattern: "/api/v2/comments/{id}/body",
		Since: Since{Read: "GET /api/v2/comments/{id}/body", Members: []string{"body"}, Match: true},
	}
	if _, err := New([]Operation{read, write}, nil, nil); err != nil {
		t.Fatalf("a catalogue refused a write that takes the ETag of its Since read: %v", err)
	}
	write.Since = Since{Match: true}
	if _, err := New([]Operation{read, write}, nil, nil); err == nil {
		t.Error("a catalogue took a write that takes If-Match and names no read to take the ETag from")
	}
}

func TestAMemberThatNamesARecordNamesAReadThatListsThem(t *testing.T) {
	t.Parallel()
	list := Operation{Name: "GET /api/v2/issues/{key}/comments", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}/comments", Label: "body"}
	post := Operation{Name: "POST /api/v2/issues/{key}/comments", Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/comments",
		Records: map[string]string{"reply_to": list.Name}, People: []string{"owner"}}
	catalogue, err := New([]Operation{list, post}, nil, nil)
	if err != nil {
		t.Fatalf("a catalogue refused a member that names the comments its read lists: %v", err)
	}
	if held, _ := catalogue.Named(post.Name); held.Records["reply_to"] != list.Name || !slices.Equal(held.People, []string{"owner"}) {
		t.Errorf("the catalogue holds %v and %v; want the records and the people the route declares", held.Records, held.People)
	}
	if held, _ := catalogue.Named(list.Name); held.Label != "body" {
		t.Errorf("the read's label is %q; want the member it declares", held.Label)
	}
	for name, read := range map[string]string{"no operation": "GET /api/v2/comments", "a write": post.Name} {
		post.Records = map[string]string{"reply_to": read}
		if _, err := New([]Operation{list, post}, nil, nil); err == nil || !strings.Contains(err.Error(), "holds no such read") {
			t.Errorf("a catalogue took a member whose records %s lists: %v", name, err)
		}
	}
}

func TestARecordReadSendsOnlyTheQueryItTakesFilledFromThePathOfTheWrite(t *testing.T) {
	t.Parallel()
	lenses := Operation{Name: "GET /api/v2/lenses", Method: http.MethodGet, Pattern: "/api/v2/lenses", Query: []Parameter{{Name: "on"}}}
	finding := Operation{Name: "POST /api/v2/issues/{key}/nodes/{id}/findings", Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/nodes/{id}/findings",
		Records: map[string]string{"id": lenses.Name + "?on=dispatch://{key}"}}
	if _, err := New([]Operation{lenses, finding}, nil, nil); err != nil {
		t.Fatalf("a catalogue refused a path value named by the lenses on the write's issue: %v", err)
	}
	for name, read := range map[string]string{"a key the read takes not": "?at=dispatch://{key}", "a path value the write has not": "?on=dispatch://{project}"} {
		finding.Records = map[string]string{"id": lenses.Name + read}
		if _, err := New([]Operation{lenses, finding}, nil, nil); err == nil || !strings.Contains(err.Error(), "sends "+lenses.Name+" the query") {
			t.Errorf("a catalogue took a record read that sends %s: %v", name, err)
		}
	}
	named, sent := RecordRead(lenses.Name + "?on=dispatch://{key}")
	filled, known := FillQuery(sent, map[string]string{"key": "DEMO-7"})
	if named != lenses.Name || !known || filled.Encode() != "on=dispatch%3A%2F%2FDEMO-7" {
		t.Errorf("the read is %q with %v (%t), want the lenses on dispatch://DEMO-7", named, filled, known)
	}
	if _, known := FillQuery(sent, map[string]string{}); known {
		t.Error("a query was filled from a path value not yet known")
	}
}

func TestAPrefixNamesARecordMemberAndAChoiceDefaultsToOneOfItsWordedValues(t *testing.T) {
	t.Parallel()
	message := Operation{Name: "POST /api/v2/issues/{key}/messages", Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/messages",
		Records: map[string]string{"target": "GET /api/v2/agents"}, Prefix: map[string]string{"target": "session:"},
		Choices: map[string]Choice{"delivery": {Values: map[string]string{"steer": "now", "btw": "BTW"}, Default: "steer"}}}
	roster := Operation{Name: "GET /api/v2/agents", Method: http.MethodGet, Pattern: "/api/v2/agents"}
	if _, err := New([]Operation{message, roster}, nil, nil); err != nil {
		t.Fatalf("a catalogue refused a prefix on a record member and a worded choice with its default: %v", err)
	}
	for name, edit := range map[string]func(*Operation){
		"a prefix on a member that names no record": func(o *Operation) { o.Prefix = map[string]string{"body": "session:"} },
		"a default that is not one of its values": func(o *Operation) {
			o.Choices = map[string]Choice{"delivery": {Values: map[string]string{"steer": "now"}, Default: "aside"}}
		},
		"a value with no words": func(o *Operation) {
			o.Choices = map[string]Choice{"delivery": {Values: map[string]string{"steer": "now", "btw": ""}, Default: "steer"}}
		},
	} {
		operation := message
		edit(&operation)
		if _, err := New([]Operation{operation, roster}, nil, nil); err == nil {
			t.Errorf("a catalogue took %s", name)
		}
	}
}

func TestAPartOfARecordIsAWriteOfItsOwnThatSendsItsMemberAlone(t *testing.T) {
	t.Parallel()
	const pattern = "/api/v2/issues/{key}"
	patch := Operation{
		Name: "PATCH " + pattern, Method: http.MethodPatch, Pattern: pattern, Group: "issues", BodyRequired: true,
		Body: json.RawMessage(`{"type":"object","properties":{"status":{"type":"string"},"check_in":{"anyOf":[{"$ref":"#/components/schemas/CheckIn"},{"type":"null"}]}}}`),
	}
	set := Operation{
		Name: "PATCH " + pattern + " check_in", Method: http.MethodPatch, Pattern: pattern, Group: "issues", BodyRequired: true,
		Within: "check_in", Body: json.RawMessage(`{"$ref":"#/components/schemas/CheckIn"}`),
		Records: map[string]string{"thread_id": "GET /api/v2/issues/{key}/comments"},
	}
	remove := Operation{
		Name: "PATCH " + pattern + " check_in=null", Method: http.MethodPatch, Pattern: pattern, Group: "issues", BodyRequired: true,
		Picks: map[string]any{"check_in": nil}, Body: json.RawMessage(`{"type":"object"}`),
	}
	comments := Operation{Name: "GET /api/v2/issues/{key}/comments", Method: http.MethodGet, Pattern: pattern + "/comments", Group: "comments"}
	catalogue, err := New([]Operation{patch, set, remove, comments}, nil, map[string]json.RawMessage{
		"CheckIn": json.RawMessage(`{"type":"object","properties":{"thread_id":{"type":"string"},"prompt":{"type":"string"},"interval_hours":{"type":"integer","enum":[1,2,4]}}}`),
	})
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	for _, tc := range []struct {
		name, body, operation, refused string
	}{
		{"a check-in", `{"check_in":{"thread_id":"T1","prompt":"Report.","interval_hours":4}}`, set.Name, ""},
		{"a check-in that changes one member", `{"check_in":{"interval_hours":2}}`, set.Name, ""},
		{"a removal of the check-in", `{"check_in":null}`, remove.Name, ""},
		{"a field of the issue", `{"status":"done"}`, patch.Name, ""},
		{"a check-in beside a field", `{"check_in":{"thread_id":"T1"},"status":"done"}`, set.Name, "sends check_in alone, and the body also holds status"},
		{"a member the check-in does not take", `{"check_in":{"owner":"x"}}`, set.Name, "body.check_in.owner is no member this route takes"},
		{"a value outside the enum of a member of the check-in", `{"check_in":{"interval_hours":3}}`, set.Name, "body.check_in.interval_hours must be one of"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := call(t, `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":`+tc.body+`}`)
			if matched, _, held := catalogue.Match(sent.Method, sent.Path, sent.Body); !held || matched.Name != tc.operation {
				t.Fatalf("the body matches %q (%v), want %q", matched.Name, held, tc.operation)
			}
			operation, _, err := catalogue.Resolve(sent)
			switch {
			case tc.refused == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.refused == "" && operation.Name != tc.operation:
				t.Fatalf("resolved to %q, want %q", operation.Name, tc.operation)
			case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
				t.Fatalf("refused as %v, want a refusal naming %q", err, tc.refused)
			}
		})
	}
	sent := call(t, `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"check_in":{"thread_id":"T1","prompt":"Report the ferry times."}}}`)
	values := catalogue.Values(set, sent, map[string]string{"key": "DEMO-1"}, nil)
	var names []string
	for _, value := range values {
		names = append(names, value.In+":"+value.Name)
		if value.Name == "check_in.prompt" && (!value.Editable || value.Type != "string" || set.Member(value.Name) != "prompt") {
			t.Errorf("the prompt of the check-in shows as %+v, want an editable string named prompt inside check_in", value)
		}
	}
	if want := []string{"path:key", "body:check_in.prompt", "body:check_in.thread_id"}; !slices.Equal(names, want) {
		t.Errorf("the row shows the values %v, want %v", names, want)
	}
	bare := catalogue.Bare(sent, "…")
	inner, _ := bare.Body["check_in"].(map[string]any)
	if inner["thread_id"] != "T1" || inner["prompt"] != "…" {
		t.Errorf("the bare call holds %v, want the thread its Records name kept and the prompt hidden", bare.Body)
	}
	if values := catalogue.Values(remove, call(t, `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"check_in":null}}`), map[string]string{"key": "DEMO-1"}, nil); len(values) != 1 {
		t.Errorf("the removal shows the values %+v, want its path alone: its head says what it removes", values)
	}
	if _, err := New([]Operation{{Name: "GET " + pattern + " check_in", Method: http.MethodGet, Pattern: pattern, Within: "check_in"}}, nil, nil); err == nil {
		t.Error("the catalogue took a read that names a part of its record")
	}
}

// TestAWriteSendsWhatItsSinceReadShowedAndAPlanNeverGivesIt: a review sends as its version the
// member of its Since read that the row showed. The catalogue refuses a declaration that sends a
// member the read does not hold, and a plan whose body gives the version; the row shows the
// version, which the person cannot change, and says when the read holds none.
func TestAWriteSendsWhatItsSinceReadShowedAndAPlanNeverGivesIt(t *testing.T) {
	t.Parallel()
	read := Operation{Name: "GET /api/v2/artifacts/{id}", Method: http.MethodGet, Pattern: "/api/v2/artifacts/{id}"}
	review := Operation{
		Name: "POST /api/v2/artifacts/{id}/reviews", Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/reviews",
		Words: map[string]string{"id": "document", "version": "version"},
		Body: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["state"],` +
			`"properties":{"state":{"type":"string"},"version":{"type":"integer"}}}`),
		Since: Since{Read: "GET /api/v2/artifacts/{id}", Members: []string{"approval.review_version"},
			Sends: map[string]string{"version": "approval.review_version"}},
	}
	catalogue, err := New([]Operation{read, review}, nil, nil)
	if err != nil {
		t.Fatalf("a catalogue refused a write that sends a member its Since read holds: %v", err)
	}
	if _, _, err := catalogue.Resolve(call(t, `{"method":"POST","path":"/api/v2/artifacts/A1/reviews","body":{"state":"approved"}}`)); err != nil {
		t.Errorf("a plan that gives no version was refused: %v", err)
	}
	_, _, err = catalogue.Resolve(call(t, `{"method":"POST","path":"/api/v2/artifacts/A1/reviews","body":{"state":"approved","version":3}}`))
	if err == nil || !strings.Contains(err.Error(), "body.version is no member a plan gives") {
		t.Errorf("a plan that gives the version was answered %v, want a refusal", err)
	}
	shown := catalogue.Sent(review, json.RawMessage(`{"approval.review_version":2}`))
	if len(shown) != 1 || shown[0].In != "body" || shown[0].Name != "version" || string(shown[0].Value) != "2" ||
		shown[0].Type != "integer" || shown[0].Editable || shown[0].Shown != "" {
		t.Errorf("the row shows the sent values %+v, want version 2 that the person cannot change", shown)
	}
	none := catalogue.Sent(review, json.RawMessage(`{"approval.review_version":null}`))
	if len(none) != 1 || string(none[0].Value) != "null" ||
		none[0].Shown != "none: the document's newest text is not saved as a version yet" {
		t.Errorf("the row shows the sent values %+v where the read holds no version, want words that say so", none)
	}
	review.Since.Sends = map[string]string{"version": "approval.version"}
	if _, err := New([]Operation{read, review}, nil, nil); err == nil {
		t.Error("a catalogue took a write that sends a member its Since read does not hold")
	}
}

// TestAWriteSendsTheListItsReadShowedAndAnEmptyOneWhereTheReadLeftItOut: a review under a request
// of two documents sends the documents its Since read answered, and the row shows them. A read
// that leaves the list out holds none: the write sends it empty, the row shows nothing of it, and
// the version beside it still says that the read holds none.
func TestAWriteSendsTheListItsReadShowedAndAnEmptyOneWhereTheReadLeftItOut(t *testing.T) {
	t.Parallel()
	read := Operation{Name: "GET /api/v2/artifacts/{id}", Method: http.MethodGet, Pattern: "/api/v2/artifacts/{id}"}
	review := Operation{
		Name: "POST /api/v2/artifacts/{id}/reviews", Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/reviews",
		Words: map[string]string{"id": "document", "version": "version"},
		Body: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["state"],"properties":{"state":{"type":"string"},` +
			`"version":{"type":"integer"},"documents":{"type":"array","items":{"type":"object","properties":{"artifact_id":{"type":"string"},"version":{"type":"integer"}}}}}}`),
		Since: Since{Read: "GET /api/v2/artifacts/{id}", Members: []string{"approval.review_version", "approval.documents"},
			Sends: map[string]string{"version": "approval.review_version", "documents": "approval.documents"}},
	}
	catalogue, err := New([]Operation{read, review}, nil, nil)
	if err != nil {
		t.Fatalf("a catalogue refused a write that sends two members its Since read holds: %v", err)
	}
	both := `[{"artifact_id":"A1","name":"spec.md","version":1},{"artifact_id":"B2","name":"verification.md","version":2}]`
	listed := catalogue.Sending(review, json.RawMessage(`{"approval.review_version":1,"approval.documents":`+both+`}`))
	if len(listed) != 2 || listed[0].Name != "documents" || string(listed[0].Value) != both || listed[1].Name != "version" || string(listed[1].Value) != "1" {
		t.Errorf("the write sends %+v, want the documents and the version its read answered", listed)
	}
	if shown := catalogue.Sent(review, json.RawMessage(`{"approval.review_version":1,"approval.documents":`+both+`}`)); len(shown) != 2 || shown[0].Editable ||
		shown[0].Shown != "spec.md version 1, verification.md version 2" {
		t.Errorf("the row shows the sent values %+v, want both, each document by its name and version, which the person cannot change", shown)
	}
	left := catalogue.Sending(review, json.RawMessage(`{"approval.review_version":1,"approval.documents":null}`))
	if len(left) != 2 || string(left[0].Value) != "[]" || string(left[1].Value) != "1" {
		t.Errorf("where the read left the documents out the write sends %+v, want an empty list beside version 1", left)
	}
	if shown := catalogue.Sent(review, json.RawMessage(`{"approval.review_version":1,"approval.documents":null}`)); len(shown) != 1 || shown[0].Name != "version" {
		t.Errorf("where the read left the documents out the row shows %+v, want the version alone", shown)
	}
	none := catalogue.Sending(review, json.RawMessage(`{"approval.review_version":null,"approval.documents":null}`))
	if len(none) != 2 || string(none[0].Value) != "[]" || string(none[1].Value) != "null" ||
		none[1].Shown != "none: the document's newest text is not saved as a version yet" {
		t.Errorf("where the read holds no version the write sends %+v, want the version null with words that say so", none)
	}
}
