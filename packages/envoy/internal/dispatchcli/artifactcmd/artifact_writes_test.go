package artifactcmd

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const issueWithNotes = `{"key":"DSP-1","artifacts":[{"id":"a1","slug":"notes-md","name":"notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP","latest_version":1}]}`

func TestDeleteRemovesALiveDocument(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-issue": {reply(issueWithNotes)}, "delete-artifact": {{Status: 204}}}}
	if err := runLeaf(t, x, "artifact", "delete", "DSP-1/artifact/notes-md"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "read-issue", "delete-artifact")
	in := x.Calls[1].In
	if in.Path["id"] != "a1" || bodyJSON(t, in.Body)["actor"] == nil {
		t.Fatalf("delete = %+v, want artifact a1 with the actor", in)
	}
	want := "Removed notes.md (notes-md) of DSP-1 permanently. Dispatch deletes its artifact row. Its name takes a new upload. No restore brings it back."
	if text := printedText(t, x); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	var details map[string]any
	if err := json.Unmarshal(x.Printed[0].Body, &details); err != nil || !reflect.DeepEqual(details, map[string]any{"issue": "DSP-1", "artifact": "a1"}) {
		t.Fatalf("details = %s", x.Printed[0].Body)
	}
}

func TestDeleteOfADeletedDocumentChangesNothing(t *testing.T) {
	deleted := `{"key":"DSP-1","artifacts":[{"id":"a1","slug":"notes-md","name":"notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP","deleted_at":"2027-01-01T10:00:00Z"}]}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-issue": {reply(deleted)}, "delete-artifact": {{Status: 204}}}}
	if err := runLeaf(t, x, "artifact", "delete", "DSP-1/artifact/notes-md"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "read-issue", "delete-artifact")
	want := "notes.md (notes-md) of DSP-1 was already deleted at 2027-01-01T10:00:00Z; this delete changed nothing, and this Dispatch does not restore documents yet."
	if text := printedText(t, x); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	var details map[string]any
	if err := json.Unmarshal(x.Printed[0].Body, &details); err != nil || !reflect.DeepEqual(details, map[string]any{"issue": "DSP-1", "artifact": "a1", "deleted_at": "2027-01-01T10:00:00Z", "changed": false}) {
		t.Fatalf("details = %s", x.Printed[0].Body)
	}
}

const (
	wholeID  = "0b0b0b0b-0000-4000-8000-000000000001"
	wholeRow = `{"id":"` + wholeID + `","slug":"empty-notes-md","name":"Empty notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP","session_id":null,"latest_version":1}`
)

func TestDeleteByWholeIDReadsTheDocumentThroughADeclaredStep(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-artifact": {reply(wholeRow)}, "delete-artifact": {{Status: 204}}}}
	if err := runLeaf(t, x, "artifact", "delete", wholeID); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "read-artifact", "delete-artifact")
	if id := x.Calls[1].In.Path["id"]; id != wholeID {
		t.Fatalf("deleted %q, want %q", id, wholeID)
	}
	want := "Removed Empty notes.md (empty-notes-md) of DSP-1 permanently. Dispatch deletes its artifact row. Its name takes a new upload. No restore brings it back."
	if text := printedText(t, x); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
}

func TestRestoreByWholeIDReadsTheDocumentThroughADeclaredStep(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-artifact":    {reply(wholeRow)},
		"restore-artifact": {reply(`{"id":"` + wholeID + `","slug":"empty-notes-md","name":"Empty notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP"}`)},
	}}
	if err := runLeaf(t, x, "artifact", "restore", wholeID); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "read-artifact", "restore-artifact")
	if text := printedText(t, x); text != "Dispatch answered the restore of Empty notes.md (empty-notes-md) of DSP-1." {
		t.Fatalf("text = %q", text)
	}
}

func TestUpdateByWholeIDReadsTheDocumentThroughADeclaredStep(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-removed-artifact": {reply(wholeRow)},
		"update-artifact":       {reply(`{"id":"` + wholeID + `","slug":"empty-notes-md","name":"Full notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP"}`)},
	}}
	if err := runLeaf(t, x, "artifact", "update", wholeID, "--name", "Full notes.md"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "read-removed-artifact", "update-artifact")
	want := "Renamed Empty notes.md (document id " + wholeID + ") to Full notes.md on DSP-1; its slug stays empty-notes-md, so every reference to it still reads it."
	if text := printedText(t, x); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
}

func TestDeleteOfAProjectDocumentNamesProjectAndSlug(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-project-artifact": {reply(`{"id":"p1","slug":"guide-md","name":"guide.md","kind":"doc","issue_key":null,"project":"DSP"}`)},
		"delete-artifact":       {refusal(400, "ARTIFACT_PROJECT_DOCUMENT")},
	}}
	err := runLeaf(t, x, "artifact", "delete", "DSP/artifact/guide-md")
	if err == nil || err.Error() != "ARTIFACT_PROJECT_DOCUMENT refused" {
		t.Fatalf("error = %v, want the server's refusal unchanged", err)
	}
	requireSteps(t, x, "read-project-artifact", "delete-artifact")
	if len(x.Printed) != 0 || len(x.WrittenLines) != 0 {
		t.Fatal("a refused delete printed a result")
	}
}

func TestRestoreAnswersTheRestore(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-issue":       {reply(issueWithNotes)},
		"restore-artifact": {reply(`{"id":"a1","slug":"notes-md","name":"notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP","write_recipients":{"known":true,"items":[],"event_ids":[]}}`)},
	}}
	if err := runLeaf(t, x, "artifact", "restore", "DSP-1/artifact/notes-md"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "read-issue", "restore-artifact")
	want := "Dispatch answered the restore of notes.md (notes-md) of DSP-1.\nRecipients: nobody."
	if text := printedText(t, x); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	if !reflect.DeepEqual(x.WrittenLines, []string{"Dispatch answered the restore of notes.md (notes-md) of DSP-1."}) {
		t.Fatalf("write lines = %q", x.WrittenLines)
	}
}

func TestUpdateRenamesAndKeepsTheSlug(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-issue-artifact": {reply(`{"items":[{"id":"a1","slug":"notes-md","name":"notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP"}],"total":1}`)},
		"update-artifact":     {reply(`{"id":"a1","slug":"notes-md","name":"Rollout notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP"}`)},
	}}
	if err := runLeaf(t, x, "artifact", "update", "DSP-1/artifact/notes-md", "--name", "Rollout notes.md"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "list-issue-artifact", "update-artifact")
	if body := bodyJSON(t, x.Calls[1].In.Body); body["name"] != "Rollout notes.md" || body["actor"] == nil {
		t.Fatalf("rename body = %v", body)
	}
	want := "Renamed notes.md (document id a1) to Rollout notes.md on DSP-1; its slug stays notes-md, so every reference to it still reads it."
	if text := printedText(t, x); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	var details map[string]any
	if err := json.Unmarshal(x.Printed[0].Body, &details); err != nil || !reflect.DeepEqual(details, map[string]any{"issue": "DSP-1", "artifact": "a1", "name": "Rollout notes.md"}) {
		t.Fatalf("details = %s", x.Printed[0].Body)
	}
}

func TestWriteLeavesRefuseBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"delete of a version", []string{"artifact", "delete", "DSP-1/artifact/notes-md@v2"}, "takes no @vN"},
		{"restore of a version", []string{"artifact", "restore", "DSP-1/artifact/notes-md@v2"}, "takes no @vN"},
		{"update of a version", []string{"artifact", "update", "DSP-1/artifact/notes-md@v2", "--name", "n.md"}, "takes no @vN"},
		{"update without a name", []string{"artifact", "update", "DSP-1/artifact/notes-md"}, "--name NAME"},
		{"delete of no reference", []string{"artifact", "delete", "not a ref"}, "is not a document reference"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{}
			err := runLeaf(t, x, tc.args...)
			requireExit(t, err, 2, tc.want)
			requireNothingSent(t, x)
		})
	}
	x := &cmdtest.Exec{}
	if err := runLeaf(t, x, "artifact", "delete"); err == nil {
		t.Fatal("delete without REF ran")
	}
	requireNothingSent(t, x)
}
