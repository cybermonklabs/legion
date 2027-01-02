package artifactcmd

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const specRow = `{"items":[{"id":"a1","slug":"spec-md","name":"spec.md","kind":"doc","issue_key":"DSP-1","project":"DSP"}],"total":1}`

func details(t *testing.T, x *cmdtest.Exec) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(x.Printed[0].Body, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestEditAppliesTheOpsAndPrintsTheTrailer(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-issue-artifact": {reply(specRow)},
		"read-artifact-text":  {reply(`{"markdown":"# Spec\n","delete_count":2}`)},
		"create-edit":         {reply(`{"applied":1,"version":{"number":4},"token":"sha256:t1","write_recipients":{"known":true,"items":[],"event_ids":[]}}`)},
	}}
	ops := `[{"op":"replace","find":"natively","with":"in place"}]`
	if err := runLeaf(t, x, "artifact", "edit", "DSP-1/artifact/spec-md", "--ops-json", ops, "--summary", "Tidy", "--precondition-json", `{"document":"sha256:p"}`); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "list-issue-artifact", "read-artifact-text", "create-edit")
	in := x.Calls[2].In
	body := bodyJSON(t, in.Body)
	if in.Path["id"] != "a1" || body["delete_count"] != 2.0 || body["summary"] != "Tidy" || body["actor"] == nil ||
		!reflect.DeepEqual(body["precondition"], map[string]any{"document": "sha256:p"}) ||
		!reflect.DeepEqual(body["ops"], []any{map[string]any{"op": "replace", "find": "natively", "with": "in place"}}) {
		t.Fatalf("edit = %+v, body %v", in, body)
	}
	want := "Applied 1 ops (version 4)\nDocument token: sha256:t1\nDelete count: 2\nRecipients: nobody."
	if text := printedText(t, x); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	if !reflect.DeepEqual(x.WrittenLines, []string{"Applied 1 ops (version 4)"}) {
		t.Fatalf("write lines = %q", x.WrittenLines)
	}
	if got := details(t, x); !reflect.DeepEqual(got, map[string]any{"issue": "DSP-1", "artifact": "a1", "applied": 1.0, "version": 4.0, "token": "sha256:t1"}) {
		t.Fatalf("details = %v", got)
	}
}

func TestEditThatChangedNothingNamesEachPart(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-issue-artifact":  {reply(specRow)},
		"read-artifact-blocks": {reply(`{"blocks":[{"id":"p1","type":"paragraph","from":0,"to":9}]}`)},
		"create-edit": {reply(`{"applied":2,"version":null,"changed":false,"unchanged_ops":[2],"lost_ops":null,` +
			`"unguarded_blocks":[{"id":"c1","token":"sha256:c"}],"written":"Wrote one line."}`)},
	}}
	ops := `[{"op":"retype","block":"p1","type":"callout"},{"op":"replace","find":"a","with":"b"}]`
	if err := runLeaf(t, x, "artifact", "edit", "DSP-1/artifact/spec-md", "--ops-json", ops, "--delete-count", "0"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "list-issue-artifact", "read-artifact-blocks", "create-edit")
	want := "Applied 2 ops; retyped 1 block; nothing changed (no new version); operation 2 changed nothing; could not confirm this edit survived, " +
		"because the live document is being reloaded or holds a tree too deep to read, or because Dispatch ran out of time to check \u2014 re-read it\n" +
		"Block guard: this edit rewrote in place a typed block the guard did not name: c1 (token sha256:c); compare its token with the one you read.\n" +
		"Wrote one line.\n" +
		"Delete count: 0\n" +
		"This edit did not carry the document's token, so read the document again before an edit that needs one."
	if text := printedText(t, x); text != want {
		t.Fatalf("text =\n%s\nwant\n%s", text, want)
	}
	want2 := map[string]any{"issue": "DSP-1", "artifact": "a1", "applied": 2.0, "changed": false, "lost_ops": nil,
		"unguarded_blocks": []any{map[string]any{"id": "c1", "token": "sha256:c"}}}
	if got := details(t, x); !reflect.DeepEqual(got, want2) {
		t.Fatalf("details = %v", got)
	}
}

func TestEditOfAProjectDocumentNamesLostOps(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-project-artifact": {reply(`{"id":"p1","slug":"guide-md","name":"guide.md","kind":"doc","issue_key":null,"project":"DSP"}`)},
		"create-edit":           {reply(`{"applied":1,"version":{"number":5},"lost_ops":[1,3],"token":"sha256:g"}`)},
	}}
	if err := runLeaf(t, x, "artifact", "edit", "DSP/artifact/guide-md", "--ops-json", `[{"op":"insert","markdown":"One more line.","after":"end"}]`, "--delete-count", "1"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "read-project-artifact", "create-edit")
	want := "Applied 1 ops (version 5); version 5 carries text the live document no longer has: a concurrent change removed what operations 1, 3 wrote \u2014 re-read the document\n" +
		"Document token: sha256:g\nDelete count: 1"
	if text := printedText(t, x); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	want2 := map[string]any{"project": "DSP", "artifact": "p1", "document": "DSP/guide-md", "applied": 1.0, "version": 5.0, "lost_ops": []any{1.0, 3.0}, "token": "sha256:g"}
	if got := details(t, x); !reflect.DeepEqual(got, want2) {
		t.Fatalf("details = %v", got)
	}
}

func TestEditThatRemovesAnOpenAskIsRefusedBeforeItIsSent(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-issue-artifact":  {reply(specRow)},
		"read-artifact-text":   {reply(`{"delete_count":0}`)},
		"read-artifact-blocks": {reply(`{"blocks":[{"id":"q1","type":"ask","from":0,"to":20}]}`)},
		"list-issue-ask":       {reply(`{"items":[{"id":"k1","block_id":"q1","block_artifact":{"id":"a1"},"question":"Ship?","state":"open"}],"total":1}`)},
	}}
	err := runLeaf(t, x, "artifact", "edit", "DSP-1/artifact/spec-md", "--ops-json", `[{"op":"delete","block":"q1"}]`)
	requireExit(t, err, 1, "OPEN_ASK_BLOCKS", "dispatch artifact edit was not called: it would remove an ask block whose ask is still open", `- "Ship?" (block q1, ask k1)`)
	requireSteps(t, x, "list-issue-artifact", "read-artifact-text", "read-artifact-blocks", "list-issue-ask")
	if len(x.Printed)+len(x.WrittenLines) != 0 {
		t.Fatal("a refused edit printed a result")
	}
}

func TestEditUsageRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no ops", []string{"DSP-1/artifact/spec-md"}, "needs --ops-json or --ops-json-file"},
		{"ops that are no JSON", []string{"DSP-1/artifact/spec-md", "--ops-json", "-"}, "--ops-json is not JSON: "},
		{"ops that are no array", []string{"DSP-1/artifact/spec-md", "--ops-json", `{"op":"replace"}`}, "--ops-json must be a JSON array of operations."},
		{"an unknown field", []string{"DSP-1/artifact/spec-md", "--ops-json", `[{"op":"replace","replace":"x"}]`},
			`unknown field "replace" in --ops-json[0]; allowed: op, find, with, occurrence, markdown, after, before, into, block, index, type, attributes`},
		{"a summary inside an op", []string{"DSP-1/artifact/spec-md", "--ops-json", `[{"op":"replace","summary":"x"}]`},
			`unknown field "summary" in --ops-json[0]; name it with its own flag, --summary`},
		{"a version", []string{"DSP-1/artifact/spec-md@v2", "--ops-json", "[]"}, "takes no @vN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{}
			err := runLeaf(t, x, append([]string{"artifact", "edit"}, tc.args...)...)
			requireExit(t, err, 2, tc.want)
			requireNothingSent(t, x)
		})
	}
}
