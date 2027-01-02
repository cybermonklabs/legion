package artifactcmd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const (
	docID     = "0b0b0b0b-0000-4000-8000-000000000001"
	issueRow  = `{"id":"` + docID + `","slug":"empty-notes-md","name":"Empty notes.md","issue_key":"DSP-1","project":"DSP","session_id":null,"kind":"doc","latest_version":1}`
	removed   = `{"id":"` + docID + `","slug":"old-notes-md","name":"Old notes.md","issue_key":"DSP-1","project":"DSP","session_id":null,"kind":"doc","latest_version":1,"deleted_at":"2026-12-30T10:00:00Z"}`
	projected = `{"id":"` + docID + `","slug":"notes-md","name":"Notes.md","issue_key":null,"project":"DSP","session_id":null,"kind":"doc","latest_version":2}`
	audience  = `"write_recipients":{"known":true,"event_ids":[17],"items":[{"kind":"session","id":"receiver","state":"subscribed"}]}`
	heard     = "Recipients: session:receiver (subscribed)."
)

func raw(body string) cmdtest.Reply { return cmdtest.Reply{Status: http.StatusOK, Body: []byte(body)} }

func page(rows ...string) cmdtest.Reply {
	return raw(`{"items":[` + strings.Join(rows, ",") + `],"total":` + strconv.Itoa(len(rows)) + `}`)
}

func run(t *testing.T, l leaf, x *cmdtest.Exec, words ...string) error {
	t.Helper()
	cmd, c := l()
	x.Cmd = cmd
	if x.Replies == nil {
		x.Replies = map[string][]cmdtest.Reply{}
	}
	if err := cmd.ParseFlags(words); err != nil {
		return clikit.Usage(err.Error())
	}
	args := cmd.Flags().Args()
	if err := cmd.ValidateArgs(args); err != nil {
		return clikit.Usage(err.Error())
	}
	err := c.Run(context.Background(), x, args)
	assertDeclared(t, c, x)
	return err
}

func assertDeclared(t *testing.T, c dispatchcli.Command, x *cmdtest.Exec) {
	t.Helper()
	decl, ok := tools.Lookup(c.Tool)
	if !ok {
		t.Fatalf("no declaration %s", c.Tool)
	}
	for _, name := range x.Names() {
		if !slices.ContainsFunc(decl.Steps, func(s tools.Step) bool { return s.Name == name }) {
			t.Errorf("%s sent the step %q, which its declaration lacks", c.Tool, name)
		}
	}
}

func assertCalls(t *testing.T, x *cmdtest.Exec, want ...string) {
	t.Helper()
	if got := x.Names(); !slices.Equal(got, want) {
		t.Fatalf("steps = %q, want %q", got, want)
	}
}

func printed(t *testing.T, x *cmdtest.Exec) cmdtest.Printed {
	t.Helper()
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want 1", len(x.Printed))
	}
	return x.Printed[0]
}

func assertUsage(t *testing.T, x *cmdtest.Exec, err error) {
	t.Helper()
	var refusal *clikit.CommandError
	if !errors.As(err, &refusal) || refusal.Exit != clikit.BadUsage {
		t.Fatalf("wanted a usage refusal, got %v", err)
	}
	if len(x.Calls) != 0 || len(x.Printed) != 0 {
		t.Fatalf("a usage refusal sent %q and printed %d results", x.Names(), len(x.Printed))
	}
}

func bodyOf(t *testing.T, call cmdtest.Call) map[string]any {
	t.Helper()
	b, err := json.Marshal(call.In.Body)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDeleteRemovesALiveIssueDocument(t *testing.T) {
	x := &cmdtest.Exec{Place: dispatchcli.Origin{SessionID: "s-1"}, Replies: map[string][]cmdtest.Reply{
		"read-issue":      {raw(`{"key":"DSP-1","artifacts":[` + issueRow + `]}`)},
		"delete-artifact": {{Status: http.StatusNoContent}},
	}}
	if err := run(t, artifactDelete, x, "DSP-1/artifact/empty-notes-md"); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, x, "read-issue", "delete-artifact")
	if id := x.Calls[1].In.Path["id"]; id != docID {
		t.Errorf("deleted %q, want %q", id, docID)
	}
	if actor, _ := bodyOf(t, x.Calls[1])["actor"].(map[string]any); actor["id"] != "s-1" || actor["kind"] != "session" {
		t.Errorf("actor = %v, want the session s-1", actor)
	}
	p := printed(t, x)
	want := "Removed Empty notes.md (empty-notes-md) of DSP-1 permanently. Dispatch deletes its artifact row. Its name takes a new upload. No restore brings it back."
	if p.Text != want {
		t.Errorf("text = %q, want %q", p.Text, want)
	}
	if string(p.Body) != `{"issue":"DSP-1","artifact":"`+docID+`"}` {
		t.Errorf("json = %s", p.Body)
	}
}

func TestDeleteOfADeletedDocumentSaysItChangedNothing(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-issue":          {raw(`{"key":"DSP-1","artifacts":[]}`)},
		"list-issue-artifact": {page(), page(removed)},
		"delete-artifact":     {{Status: http.StatusNoContent}},
	}}
	if err := run(t, artifactDelete, x, "DSP-1/artifact/old-notes-md"); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, x, "read-issue", "list-issue-artifact", "list-issue-artifact", "delete-artifact")
	if got := x.Calls[2].In.Query.Get("include_deleted"); got != "true" {
		t.Errorf("the second list sent include_deleted=%q, want true", got)
	}
	p := printed(t, x)
	want := "Old notes.md (old-notes-md) of DSP-1 was already deleted at 2026-12-30T10:00:00Z; this delete changed nothing, and this Dispatch does not restore documents yet."
	if p.Text != want {
		t.Errorf("text = %q, want %q", p.Text, want)
	}
	if string(p.Body) != `{"issue":"DSP-1","artifact":"`+docID+`","deleted_at":"2026-12-30T10:00:00Z","changed":false}` {
		t.Errorf("json = %s", p.Body)
	}
}

func TestDeleteByWholeIDReadsTheDocumentThroughADeclaredStep(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-artifact":   {raw(issueRow)},
		"delete-artifact": {{Status: http.StatusNoContent}},
	}}
	if err := run(t, artifactDelete, x, docID); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, x, "read-artifact", "delete-artifact")
	if !strings.HasPrefix(printed(t, x).Text, "Removed Empty notes.md (empty-notes-md) of DSP-1 permanently.") {
		t.Errorf("text = %q", printed(t, x).Text)
	}
}

func TestDeleteRefusalPrintsNothing(t *testing.T) {
	refusal := clikit.Failure(clikit.Problem{Code: "ARTIFACT_NOT_UNTOUCHED", Detail: "The document holds writing."})
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-issue":      {raw(`{"key":"DSP-1","artifacts":[` + issueRow + `]}`)},
		"delete-artifact": {{Err: refusal}},
	}}
	if err := run(t, artifactDelete, x, "DSP-1/artifact/empty-notes-md"); !errors.Is(err, refusal) {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if len(x.Printed) != 0 {
		t.Fatalf("a refused delete printed %#v", x.Printed)
	}
}

func TestManageUsageAndDryRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		l     leaf
		words []string
	}{
		{"delete with no REF", artifactDelete, nil},
		{"delete with a bad REF", artifactDelete, []string{"not a ref"}},
		{"delete with two REFs", artifactDelete, []string{"DSP-1/spec", "DSP-1/plan"}},
		{"restore with a bad REF", artifactRestore, []string{"not a ref"}},
		{"update with no name", artifactUpdate, []string{"DSP-1/artifact/notes-md"}},
		{"update with a blank name", artifactUpdate, []string{"DSP-1/artifact/notes-md", "--name", "  "}},
		{"update with a bad REF", artifactUpdate, []string{"not a ref", "--name", "N"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{}
			assertUsage(t, x, run(t, tc.l, x, tc.words...))
		})
	}
	for _, tc := range []struct {
		name  string
		l     leaf
		words []string
		want  string
	}{
		{"delete", artifactDelete, []string{"DSP-1/artifact/empty-notes-md"}, "{\n  \"artifact\": \"DSP-1/artifact/empty-notes-md\"\n}"},
		{"restore", artifactRestore, []string{"DSP-1/artifact/old-notes-md"}, "{\n  \"artifact\": \"DSP-1/artifact/old-notes-md\"\n}"},
		{"update", artifactUpdate, []string{"DSP-1/artifact/notes-md", "--name", "Rollout notes.md"}, "{\n  \"artifact\": \"DSP-1/artifact/notes-md\",\n  \"name\": \"Rollout notes.md\"\n}"},
	} {
		t.Run("dry run of "+tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Dry: true}
			if err := run(t, tc.l, x, tc.words...); err != nil {
				t.Fatal(err)
			}
			if len(x.Calls) != 0 {
				t.Fatalf("a dry run sent %q", x.Names())
			}
			if p := printed(t, x); p.Kind != clikit.Composite || p.Text != tc.want {
				t.Errorf("dry run printed %q as %s, want %q", p.Text, p.Kind, tc.want)
			}
		})
	}
}

func TestRestoreSendsTheRemovedDocument(t *testing.T) {
	answer := `{"id":"` + docID + `","slug":"old-notes-md","name":"Old notes.md","issue_key":"DSP-1","project":"DSP","kind":"doc",` + audience + `}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-issue":          {raw(`{"key":"DSP-1","artifacts":[]}`)},
		"list-issue-artifact": {page(), page(removed)},
		"restore-artifact":    {raw(answer)},
	}}
	if err := run(t, artifactRestore, x, "DSP-1/artifact/old-notes-md"); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, x, "read-issue", "list-issue-artifact", "list-issue-artifact", "restore-artifact")
	if id := x.Calls[3].In.Path["id"]; id != docID {
		t.Errorf("restored %q, want %q", id, docID)
	}
	p := printed(t, x)
	if want := "Dispatch answered the restore of Old notes.md (old-notes-md) of DSP-1.\n" + heard; p.Text != want {
		t.Errorf("text = %q, want %q", p.Text, want)
	}
	if string(p.Body) != answer {
		t.Errorf("json = %s, want the answer", p.Body)
	}
}

func TestRestoreRefusalOfThisDispatchIsTheError(t *testing.T) {
	refusal := clikit.Failure(clikit.Problem{Code: "RESTORE_NOT_AVAILABLE", Detail: "This Dispatch does not restore documents yet."})
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-issue":          {raw(`{"key":"DSP-1","artifacts":[]}`)},
		"list-issue-artifact": {page(), page(removed)},
		"restore-artifact":    {{Err: refusal}},
	}}
	if err := run(t, artifactRestore, x, "DSP-1/artifact/old-notes-md"); !errors.Is(err, refusal) {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if len(x.Printed) != 0 {
		t.Fatalf("a refused restore printed %#v", x.Printed)
	}
}

func TestUpdateRenamesAndKeepsTheSlug(t *testing.T) {
	answer := `{"id":"` + docID + `","slug":"notes-md","name":"Rollout notes.md","issue_key":null,"project":"DSP","kind":"doc",` + audience + `}`
	for _, tc := range []struct {
		name   string
		topics []string
		known  bool
		note   string
	}{
		{"a session that follows the document", []string{"notifications.dispatch.document.DSP.>"}, true, ""},
		{"a session whose topics are not known", nil, false, ""},
		{"a session that does not follow the document", []string{"notifications.dispatch.issue.DSP.>"}, true,
			" (not subscribed to DSP/notes-md; envoy_subscribe notifications.dispatch.document.DSP.notes-md.> for every event on it)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Topics: tc.topics, TopicsKnown: tc.known, Replies: map[string][]cmdtest.Reply{
				"read-project-artifact": {raw(projected)},
				"update-artifact":       {raw(answer)},
			}}
			if err := run(t, artifactUpdate, x, "DSP/artifact/notes-md", "--name", "Rollout notes.md"); err != nil {
				t.Fatal(err)
			}
			assertCalls(t, x, "read-project-artifact", "update-artifact")
			body := bodyOf(t, x.Calls[1])
			if body["name"] != "Rollout notes.md" || body["actor"] == nil {
				t.Errorf("body = %v, want the name and the actor", body)
			}
			p := printed(t, x)
			want := "Renamed Notes.md (document id " + docID + ") to Rollout notes.md on DSP/notes-md; its slug stays notes-md, so every reference to it still reads it." + tc.note + "\n" + heard
			if p.Text != want {
				t.Errorf("text = %q, want %q", p.Text, want)
			}
			if string(p.Body) != answer {
				t.Errorf("json = %s, want the answer", p.Body)
			}
		})
	}
}

func TestUpdateOfARemovedDocumentReadsItForTheRefusal(t *testing.T) {
	refusal := clikit.Failure(clikit.Problem{Code: "ARTIFACT_DELETED", Detail: "The document was deleted."})
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-issue-artifact":   {page(), page(removed)},
		"read-removed-artifact": {{Err: refusal}},
	}}
	if err := run(t, artifactUpdate, x, "DSP-1/artifact/old-notes-md", "--name", "New.md"); !errors.Is(err, refusal) {
		t.Fatalf("err = %v, want the refusal", err)
	}
	assertCalls(t, x, "list-issue-artifact", "list-issue-artifact", "read-removed-artifact")
}

func TestUpdateByWholeIDReadsTheDocumentThroughADeclaredStep(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-removed-artifact": {raw(issueRow)},
		"update-artifact":       {raw(`{"id":"` + docID + `","slug":"empty-notes-md","name":"Full notes.md"}`)},
	}}
	if err := run(t, artifactUpdate, x, docID, "--name", "Full notes.md"); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, x, "read-removed-artifact", "update-artifact")
	want := "Renamed Empty notes.md (document id " + docID + ") to Full notes.md on DSP-1; its slug stays empty-notes-md, so every reference to it still reads it."
	if p := printed(t, x); p.Text != want {
		t.Errorf("text = %q, want %q", p.Text, want)
	}
}
