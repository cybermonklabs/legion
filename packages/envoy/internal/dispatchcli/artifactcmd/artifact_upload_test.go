package artifactcmd

import (
	"bytes"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const emptyPage = `{"items":[],"total":0}`

func uploadAnswer(kind, slug string, version int) cmdtest.Reply {
	return reply(`{"artifact":{"id":"a1","slug":"` + slug + `","name":"notes.md","kind":"` + kind + `","issue_key":"DSP-1","project":"DSP","latest_version":` + itoa(version) + `},"version":{"number":` + itoa(version) + `}}`)
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func roundTripReply(markdown string) cmdtest.Reply {
	b, _ := json.Marshal(map[string]string{"markdown": markdown})
	return reply(string(b))
}

func TestUploadContentFileBounds(t *testing.T) {
	for _, source := range []struct{ name, path string }{{"file", "big.md"}, {"stdin", "-"}} {
		t.Run(source.name+" at the object limit exits 1 with CAP_EXCEEDED and no request", func(t *testing.T) {
			x := &cmdtest.Exec{Files: map[string][]byte{source.path: bytes.Repeat([]byte("a"), 26_214_400)}}
			err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content-file", source.path)
			requireExit(t, err, 1, "CAP_EXCEEDED", "a markdown document is at most 1 MiB")
			requireNothingSent(t, x)
		})
		t.Run(source.name+" one byte past the object limit exits 2 naming the flag and its limit", func(t *testing.T) {
			x := &cmdtest.Exec{Files: map[string][]byte{source.path: bytes.Repeat([]byte("a"), 26_214_401)}}
			err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content-file", source.path)
			requireExit(t, err, 2, "--content-file", "26214400")
			requireNothingSent(t, x)
		})
	}
	t.Run("1,048,576 bytes reach the round trip and 1,048,577 exit 1", func(t *testing.T) {
		at := strings.Repeat("a", 1_048_575) + "\n"
		x := &cmdtest.Exec{Files: map[string][]byte{"-": []byte(at)}, Replies: map[string][]cmdtest.Reply{
			"round-trip-markdown": {roundTripReply(at)}, "list-issue-artifact": {reply(emptyPage)}, "upload-issue-artifact": {uploadAnswer("doc", "notes-md", 1)},
		}}
		if err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content-file", "-"); err != nil {
			t.Fatal(err)
		}
		if got := bodyJSON(t, x.Calls[2].In.Body)["content"]; got != at {
			t.Fatalf("upload content has %d bytes, want the 1,048,576 read", len(got.(string)))
		}
		over := &cmdtest.Exec{Files: map[string][]byte{"-": []byte(at + "b")}}
		err := runLeaf(t, over, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content-file", "-")
		requireExit(t, err, 1, "CAP_EXCEEDED")
		requireNothingSent(t, over)
	})
}

func TestUploadSummaryFileBounds(t *testing.T) {
	summary := strings.Repeat("s", 1_048_576)
	x := &cmdtest.Exec{Files: map[string][]byte{"summary.txt": []byte(summary)}, Replies: map[string][]cmdtest.Reply{
		"round-trip-markdown": {roundTripReply("# Notes\n")}, "list-issue-artifact": {reply(emptyPage)}, "upload-issue-artifact": {uploadAnswer("doc", "notes-md", 1)},
	}}
	if err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content", "# Notes\n", "--summary-file", "summary.txt"); err != nil {
		t.Fatal(err)
	}
	if got := bodyJSON(t, x.Calls[2].In.Body)["summary"]; got != summary {
		t.Fatal("the 1,048,576-byte summary did not reach the upload")
	}
	over := &cmdtest.Exec{Files: map[string][]byte{"summary.txt": []byte(summary + "s")}}
	err := runLeaf(t, over, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content", "# Notes\n", "--summary-file", "summary.txt")
	requireExit(t, err, 2, "--summary-file", "1048576")
	requireNothingSent(t, over)
}

func TestUploadSendsTextThatDiffersOnlyInFinalLineFeedAsWritten(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"round-trip-markdown": {roundTripReply("# Title\n\nBody text\n")}, "list-issue-artifact": {reply(emptyPage)}, "upload-issue-artifact": {uploadAnswer("doc", "notes-md", 1)},
	}}
	if err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content", "# Title\n\nBody text"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "round-trip-markdown", "list-issue-artifact", "upload-issue-artifact")
	if trip := bodyJSON(t, x.Calls[0].In.Body); trip["markdown"] != "# Title\n\nBody text" || trip["new_document"] != true {
		t.Fatalf("round trip body = %v, want the text as a new document", trip)
	}
	if got := bodyJSON(t, x.Calls[2].In.Body)["content"]; got != "# Title\n\nBody text" {
		t.Fatalf("upload content = %q, want the text as written", got)
	}
	want := "Uploaded notes.md as version 1, a document (kind doc; artifact slug notes-md; dispatch://DSP-1/artifact/notes-md)"
	if text := printedText(t, x); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	if !reflect.DeepEqual(x.WrittenLines, []string{want}) {
		t.Fatalf("write lines = %q, want the Uploaded line once", x.WrittenLines)
	}
}

func TestUploadSendsStoredTextWhenOnlyAttributeOrderDiffers(t *testing.T) {
	given := "# Plan\n\n:::check{#c1 run=\"make test\" title=\"Tests pass\"}\nBody\n:::\n"
	stored := "# Plan\n\n:::check{#c1 title=\"Tests pass\" run=\"make test\"}\nBody\n:::\n"
	x := &cmdtest.Exec{Files: map[string][]byte{"plan.md": []byte(given)}, Replies: map[string][]cmdtest.Reply{
		"round-trip-markdown": {roundTripReply(stored)}, "list-issue-artifact": {reply(emptyPage)}, "upload-issue-artifact": {uploadAnswer("doc", "notes-md", 2)},
	}}
	if err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content-file", "plan.md"); err != nil {
		t.Fatal(err)
	}
	if got := bodyJSON(t, x.Calls[2].In.Body)["content"]; got != stored {
		t.Fatalf("upload content = %q, want the stored text", got)
	}
	want := "Uploaded notes.md as version 2, a document (kind doc; artifact slug notes-md; dispatch://DSP-1/artifact/notes-md)\n" +
		"This upload put the attributes of check block c1 (line 3) in the order Dispatch stores: id, title, run."
	if text := printedText(t, x); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
}

func TestUploadRefusesAnyOtherSpellingChange(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"round-trip-markdown": {roundTripReply("# Title\n\nHello  world, again.\n")}}}
	err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content", "# Title\n\nHello world, again.\n")
	requireExit(t, err, 2, "Dispatch stores this text under another spelling: line 3 reads the space", "given line 3: \"Hello world, again.\"", "stored line 3: \"Hello  world, again.\"")
	requireSteps(t, x, "round-trip-markdown")
	if len(x.Printed) != 0 {
		t.Fatal("a refused upload printed a result")
	}
}

func TestUploadMarkdownPathSkipsSpellingCheck(t *testing.T) {
	file := []byte("# Title\n\nHello world\n")
	x := &cmdtest.Exec{Files: map[string][]byte{"notes.md": file}, Replies: map[string][]cmdtest.Reply{
		"round-trip-file": {roundTripReply("# Title\n\nHello  world\n")}, "list-issue-artifact": {reply(emptyPage)}, "upload-issue-artifact": {uploadAnswer("doc", "notes-md", 1)},
	}}
	if err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--path", "notes.md"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "round-trip-file", "list-issue-artifact", "upload-issue-artifact")
	form, ok := x.Calls[2].In.Body.(*dispatchcli.Multipart)
	if !ok || len(form.Files) != 1 || !bytes.Equal(form.Files[0].Body, file) || form.Files[0].Name != "notes.md" || form.Files[0].ContentType != "text/markdown" {
		t.Fatalf("upload body = %#v, want the file's bytes as text/markdown", x.Calls[2].In.Body)
	}
	if form.Fields[0] != (dispatchcli.FormField{Name: "name", Value: "notes.md"}) || form.Fields[len(form.Fields)-1].Name != "actor" {
		t.Fatalf("form fields = %+v, want name first and actor last", form.Fields)
	}
}

func TestUploadPreconditionRequiredIsNamedByItsCode(t *testing.T) {
	for _, status := range []int{400, 428} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
			"round-trip-markdown":   {roundTripReply("# New\n")},
			"list-issue-artifact":   {reply(`{"items":[{"id":"a1","slug":"notes-md","name":"notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP"}],"total":1}`)},
			"read-artifact-text":    {reply(`{"delete_count":0}`)},
			"upload-issue-artifact": {refusal(status, "PRECONDITION_REQUIRED")},
		}}
		err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content", "# New\n", "--force")
		if err == nil || !strings.Contains(err.Error(), "PRECONDITION_REQUIRED") {
			t.Fatalf("status %d: error = %v, want the refusal named by PRECONDITION_REQUIRED", status, err)
		}
		requireSteps(t, x, "round-trip-markdown", "list-issue-artifact", "read-artifact-text", "upload-issue-artifact")
		if got := bodyJSON(t, x.Calls[3].In.Body)["delete_count"]; got != 0.0 {
			t.Fatalf("delete_count = %v, want the count read just before the write", got)
		}
	}
}

func TestUploadOverAnExistingNameWithoutForce(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"round-trip-markdown": {roundTripReply("# New\n")},
		"list-issue-artifact": {reply(`{"items":[{"id":"a1","slug":"notes-md","name":"notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP","latest_version":3}],"total":1}`)},
		"read-artifact":       {reply(`{"id":"a1","slug":"notes-md","name":"notes.md","kind":"doc","created_by":{"kind":"user","id":"u0"},"selected_version":{"number":3,"authors":[{"kind":"user","id":"u1"},{"kind":"session","id":"s1"}]}}`)},
	}}
	err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content", "# New\n")
	requireExit(t, err, 2, "issue DSP-1 already holds notes.md (slug notes-md, kind doc) at version 3, which user u1 and session s1 wrote. Use dispatch artifact edit to edit an existing document.")
	requireSteps(t, x, "round-trip-markdown", "list-issue-artifact", "read-artifact")
	if q := x.Calls[2].In.Query; !reflect.DeepEqual(q, url.Values{"version": {"3"}}) {
		t.Fatalf("read query = %v, want the newest version", q)
	}
}

func TestUploadEmptyDocument(t *testing.T) {
	x := &cmdtest.Exec{Env: map[string]string{"LEGION_ISSUE": "DSP-1"}, Replies: map[string][]cmdtest.Reply{"upload-issue-artifact": {uploadAnswer("doc", "notes-md", 1)}}}
	if err := runLeaf(t, x, "artifact", "upload", "--name", "notes.md"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "upload-issue-artifact")
	if in := x.Calls[0].In; in.Path["key"] != "DSP-1" || bodyJSON(t, in.Body)["content"] != nil {
		t.Fatalf("upload = %+v, want LEGION_ISSUE's issue and no content", in)
	}
	want := "Made notes.md as an empty document (artifact slug notes-md; dispatch://DSP-1/artifact/notes-md). Write in it with dispatch artifact edit."
	if text := printedText(t, x); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
}

func TestUploadProjectDocument(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"round-trip-markdown":     {roundTripReply("# Guide\n")},
		"list-project-artifact":   {reply(emptyPage)},
		"upload-project-artifact": {reply(`{"artifact":{"id":"a9","slug":"guide-md","name":"guide.md","kind":"doc","issue_key":null,"project":"DSP"},"version":{"number":1},"write_recipients":{"known":true,"recipients":[]}}`)},
	}}
	if err := runLeaf(t, x, "artifact", "upload", "--project", "DSP", "--name", " guide.md ", "--content", "# Guide\n"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "round-trip-markdown", "list-project-artifact", "upload-project-artifact")
	if in := x.Calls[1].In; in.Path["key"] != "DSP" || !reflect.DeepEqual(in.Query, url.Values{"issue": {"none"}, "reference": {"guide.md"}, "limit": {"200"}}) {
		t.Fatalf("list = %+v, want the project's unlinked documents named guide.md", in)
	}
	var details map[string]any
	if err := json.Unmarshal(x.Printed[0].Body, &details); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(details, map[string]any{"project": "DSP", "artifact": "a9", "document": "DSP/guide-md", "version": 1.0}) {
		t.Fatalf("details = %v", details)
	}
	if !strings.HasPrefix(x.Printed[0].Text, "Uploaded guide.md as version 1, a document (kind doc; artifact slug guide-md; dispatch://DSP/artifact/guide-md)") {
		t.Fatalf("text = %q", x.Printed[0].Text)
	}
}

func TestUploadGivenDeleteCountSkipsTheRead(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"round-trip-markdown": {roundTripReply("# New\n")}, "upload-issue-artifact": {uploadAnswer("doc", "notes-md", 4)},
	}}
	if err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content", "# New\n", "--force", "--delete-count", "2", "--precondition-json", `{"document":"sha256:ab"}`); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "round-trip-markdown", "upload-issue-artifact")
	body := bodyJSON(t, x.Calls[1].In.Body)
	if body["delete_count"] != 2.0 || !reflect.DeepEqual(body["precondition"], map[string]any{"document": "sha256:ab"}) {
		t.Fatalf("upload body = %v, want the given count and token", body)
	}
	if trip := bodyJSON(t, x.Calls[0].In.Body); trip["new_document"] != nil {
		t.Fatalf("forced round trip = %v, want no new_document", trip)
	}
}

func TestUploadUsageRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"path and content", []string{"--issue", "DSP-1", "--name", "n.md", "--path", "n.md", "--content", "x"}, "Use at most one of path and content."},
		{"no owner", []string{"--name", "n.md", "--content", "x"}, "Use one of issue or project and give the upload's name."},
		{"both owners", []string{"--issue", "DSP-1", "--project", "DSP", "--name", "n.md"}, "Use one of issue or project"},
		{"content under a file name", []string{"--issue", "DSP-1", "--name", "rows.jsonl", "--content", "{}"}, `"rows.jsonl" is not a Markdown name`},
		{"stdin path as content", []string{"--issue", "DSP-1", "--name", "n.md", "--content", "/dev/stdin"}, "--content-file -"},
		{"bad precondition", []string{"--issue", "DSP-1", "--name", "n.md", "--content", "x", "--precondition-json", `{"blocks":[]}`}, "--precondition-json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{}
			err := runLeaf(t, x, append([]string{"artifact", "upload"}, tc.args...)...)
			requireExit(t, err, 2, tc.want)
			requireNothingSent(t, x)
		})
	}
}

func TestUploadDryRunPrintsItsInput(t *testing.T) {
	x := &cmdtest.Exec{Dry: true, Files: map[string][]byte{"-": []byte("# Notes\n")}}
	if err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content-file", "-", "--force"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x)
	want := "{\n  \"issue\": \"DSP-1\",\n  \"name\": \"notes.md\",\n  \"content\": \"# Notes\\n\",\n  \"force\": true\n}"
	if text := printedText(t, x); text != want {
		t.Fatalf("dry run = %q, want %q", text, want)
	}
}

func TestUploadAppendsRecipients(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"round-trip-markdown": {roundTripReply("# N\n")}, "list-issue-artifact": {reply(emptyPage)},
		"upload-issue-artifact": {reply(`{"artifact":{"id":"a1","slug":"notes-md","name":"notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP"},"version":{"number":1},"write_recipients":{"known":true,"items":[],"event_ids":[]}}`)},
	}}
	if err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content", "# N\n"); err != nil {
		t.Fatal(err)
	}
	if text := printedText(t, x); !strings.HasSuffix(text, ")\nRecipients: nobody.") {
		t.Fatalf("text = %q, want the Recipients line below the result", text)
	}
}
