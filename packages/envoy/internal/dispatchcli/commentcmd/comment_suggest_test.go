package commentcmd

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

// declared holds each step that comment suggest sends to the declaration of dispatch_suggest: the
// step is declared, and each query key and body member it sends is one that its route lists.
type declared struct {
	*cmdtest.Exec
	t *testing.T
}

func (x declared) Step(ctx context.Context, name string, in dispatchcli.StepInput, answer any) (dispatchclient.Answer, error) {
	x.t.Helper()
	decl, _ := tools.Lookup("dispatch_suggest")
	at := slices.IndexFunc(decl.Steps, func(s tools.Step) bool { return s.Name == name })
	if at < 0 {
		x.t.Fatalf("comment suggest sent the step %q, which dispatch_suggest does not declare", name)
	}
	route := decl.Steps[at].Route
	for key := range in.Query {
		if !slices.Contains(route.QueryKeys, key) {
			x.t.Errorf("step %q sent the query key %q; its route lists %q", name, key, route.QueryKeys)
		}
	}
	if in.Body != nil {
		encoded, _ := json.Marshal(in.Body)
		var members map[string]json.RawMessage
		_ = json.Unmarshal(encoded, &members)
		for member := range members {
			if !slices.Contains(route.BodyMembers, member) {
				x.t.Errorf("step %q sent the body member %q; its route lists %q", name, member, route.BodyMembers)
			}
		}
	}
	return x.Exec.Step(ctx, name, in, answer)
}

func suggest(t *testing.T, x *cmdtest.Exec, argv ...string) error {
	t.Helper()
	l := registered().leaf(t, "dispatch comment suggest")
	if err := l.cmd.ParseFlags(argv); err != nil {
		return err
	}
	if x.Replies == nil {
		x.Replies = map[string][]cmdtest.Reply{}
	}
	x.Cmd = l.cmd
	return l.c.Run(t.Context(), declared{x, t}, l.cmd.Flags().Args())
}

func shellWords(line string) []string {
	var words []string
	var word strings.Builder
	quoted, started := false, false
	for _, r := range line {
		switch {
		case r == '\'':
			quoted, started = !quoted, true
		case r == ' ' && !quoted:
			if started {
				words = append(words, word.String())
			}
			word.Reset()
			started = false
		default:
			word.WriteRune(r)
			started = true
		}
	}
	if started {
		words = append(words, word.String())
	}
	return words
}

func TestCommentSuggestRunsEachExampleOfItsDeclaration(t *testing.T) {
	decl, ok := tools.Lookup("dispatch_suggest")
	if !ok || len(decl.Commands) == 0 || len(decl.Commands[0].Examples) == 0 {
		t.Fatal("UNKNOWN: dispatch_suggest declares no example, so none was run")
	}
	for _, example := range decl.Commands[0].Examples {
		words := shellWords(example)
		if !slices.Equal(words[:3], []string{"dispatch", "comment", "suggest"}) {
			t.Fatalf("example %q does not run dispatch comment suggest", example)
		}
		x := &cmdtest.Exec{Place: hostPlace, Dry: true}
		if err := suggest(t, x, words[3:]...); err != nil {
			t.Fatalf("example %q: %v", example, err)
		}
		if len(x.Calls) != 0 || len(x.Printed) != 1 {
			t.Fatalf("example %q as a dry run: steps %v, printed %d", example, x.Names(), len(x.Printed))
		}
	}
}

func TestCommentSuggestOnAnIssueDocumentPostsOneSuggestion(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"list-issue-artifact":  {cmdtest.JSON(map[string]any{"items": []map[string]any{{"id": wholeA, "slug": "plan-md", "issue_key": "DSP-1", "project": "DSP"}}, "total": 1})},
		"create-issue-comment": {{Status: 201, Body: []byte(`{"id":"` + wholeB + `","issue_key":"DSP-1",` + nobody + `}`)}},
	}}
	if err := suggest(t, x, "--artifact", "DSP-1/artifact/plan-md", "--quote", "old wording", "--replace-with", "new wording"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"list-issue-artifact", "create-issue-comment"}) || x.Calls[0].In.Path["key"] != "DSP-1" || x.Calls[0].In.Query.Get("slug") != "plan-md" || x.Calls[1].In.Path["key"] != "DSP-1" {
		t.Fatalf("calls %+v", x.Calls)
	}
	want := posts.SuggestionPost{Anchor: &posts.AnchorInput{Artifact: wholeA, Quote: new("old wording")}, Suggestion: posts.SuggestionChange{ReplaceWith: "new wording"}, Actor: hostActor()}
	if !reflect.DeepEqual(x.Calls[1].In.Body, want) {
		t.Fatalf("body %+v; want %+v", x.Calls[1].In.Body, want)
	}
	encoded, _ := json.Marshal(x.Calls[1].In.Body)
	var members map[string]json.RawMessage
	_ = json.Unmarshal(encoded, &members)
	if _, sent := members["body"]; sent {
		t.Fatalf("a suggestion with no --body sent %s; today's command leaves body out", encoded)
	}
	head := "Posted suggestion " + wholeB
	if !slices.Equal(x.WrittenLines, []string{head}) {
		t.Fatalf("written %q; want %q", x.WrittenLines, head)
	}
	if got := printed(t, x); got != head+"\nRecipients: nobody." {
		t.Fatalf("text %q", got)
	}
}

func TestCommentSuggestOnAProjectDocumentPostsOnTheDocumentAndNamesItsTopic(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, TopicsKnown: true, Files: map[string][]byte{"why.md": []byte("The old wording is ambiguous.")}, Replies: map[string][]cmdtest.Reply{
		"read-project-artifact":   {cmdtest.JSON(map[string]any{"id": wholeA, "slug": "runbook-md", "issue_key": nil, "project": "CORE"})},
		"create-document-comment": {{Status: 201, Body: []byte(`{"id":"` + wholeB + `","issue_key":null,"artifact_id":"` + wholeA + `"}`)}},
	}}
	if err := suggest(t, x, "--artifact", "CORE/artifact/runbook-md", "--quote", "all replicas", "--occurrence", "1", "--replace-with", "each production replica", "--body-file", "why.md"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"read-project-artifact", "create-document-comment"}) || x.Calls[0].In.Path["key"] != "CORE" || x.Calls[0].In.Path["slug"] != "runbook-md" || x.Calls[1].In.Path["id"] != wholeA {
		t.Fatalf("calls %+v", x.Calls)
	}
	want := posts.SuggestionPost{Body: new("The old wording is ambiguous."), Anchor: &posts.AnchorInput{Artifact: wholeA, Quote: new("all replicas"), Occurrence: new(1)}, Suggestion: posts.SuggestionChange{ReplaceWith: "each production replica"}, Actor: hostActor()}
	if !reflect.DeepEqual(x.Calls[1].In.Body, want) {
		t.Fatalf("body %+v; want %+v", x.Calls[1].In.Body, want)
	}
	if got, want := printed(t, x), "Posted suggestion "+wholeB+" (not subscribed to CORE/runbook-md; envoy_subscribe notifications.dispatch.document.CORE.runbook-md.> for every event on it)"; got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
}

func TestCommentSuggestOnAPlanNamesTheIssueTopicAndTheThreadItJoined(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, TopicsKnown: true, Replies: map[string][]cmdtest.Reply{
		"read-issue":           {cmdtest.JSON(map[string]any{"key": "DSP-42", "plan_artifact_id": wholeA})},
		"read-artifact":        {cmdtest.JSON(map[string]any{"id": wholeA, "slug": "plan-md", "issue_key": "DSP-42", "project": "DSP"})},
		"create-issue-comment": {{Status: 201, Body: []byte(`{"id":"` + wholeB + `","issue_key":"DSP-42","joined_thread":"` + wholeB + `"}`)}},
	}}
	if err := suggest(t, x, "--artifact", "DSP-42/plan", "--quote", "a", "--replace-with", ""); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"read-issue", "read-artifact", "create-issue-comment"}) || x.Calls[2].In.Path["key"] != "DSP-42" {
		t.Fatalf("calls %+v", x.Calls)
	}
	if body := x.Calls[2].In.Body.(posts.SuggestionPost); body.Suggestion.ReplaceWith != "" || body.Anchor.Artifact != wholeA {
		t.Fatalf("body %+v", body)
	}
	want := "Posted suggestion " + wholeB + " (not subscribed to DSP-42; envoy_subscribe notifications.dispatch.issue.DSP.DSP-42.> for every event on it)" +
		"\nYou now follow this thread: a person's replies in it reach you directly; dispatch comment unfollow " + wholeB + " leaves it."
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
}

func TestCommentSuggestFindsTheIssueOfAnExternalReference(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"list-issue-by-reference": {cmdtest.JSON(map[string]any{"items": []map[string]any{{"key": "DSP-9"}}, "total": 1})},
		"read-issue":              {cmdtest.JSON(map[string]any{"key": "DSP-9", "primary_artifact_id": wholeA})},
		"read-artifact":           {cmdtest.JSON(map[string]any{"id": wholeA, "slug": "spec", "issue_key": "DSP-9", "project": "DSP"})},
		"create-issue-comment":    {{Status: 201, Body: []byte(`{"id":"` + wholeB + `","issue_key":"DSP-9"}`)}},
	}}
	if err := suggest(t, x, "--artifact", "acme/site#12", "--quote", "a", "--replace-with", "b"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"list-issue-by-reference", "read-issue", "read-artifact", "create-issue-comment"}) || x.Calls[0].In.Query.Get("ref") != "acme/site#12" || x.Calls[3].In.Path["key"] != "DSP-9" {
		t.Fatalf("calls %+v", x.Calls)
	}
}

func TestCommentSuggestRefusesBadInputBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"--artifact", "dispatch://DSP-1/artifact/spec@v2", "--quote", "old wording", "--replace-with", "new wording"}, "dispatch comment suggest acts on the live document, so the version ref dispatch://DSP-1/artifact/spec@v2 names would be dropped: drop its @v2"},
		{[]string{"--artifact", "spec", "--quote", "a", "--replace-with", "b"}, `"spec"`},
		{[]string{"--quote", "a", "--replace-with", "b"}, "--artifact"},
		{[]string{"--artifact", "agent/" + session + "/artifact/notes-md", "--quote", "a", "--replace-with", "b"}, "agent/" + session + "/artifact/notes-md"},
		{[]string{"--artifact", "DSP-1/spec", "--replace-with", "b"}, "--quote"},
		{[]string{"--artifact", "DSP-1/spec", "--quote", "a"}, "--replace-with"},
		{[]string{"--artifact", "DSP-1/spec", "--quote", "a", "--replace-with", "b", "--occurrence", "-1"}, "--occurrence"},
		{[]string{"--artifact", "DSP-1/spec", "--quote", "/dev/stdin", "--replace-with", "b"}, "--quote-file -"},
	} {
		x := &cmdtest.Exec{Place: hostPlace}
		if got := usage(t, suggest(t, x, tc.argv...), x); !strings.Contains(got, tc.want) {
			t.Errorf("%v: %q; want it to hold %q", tc.argv, got, tc.want)
		}
	}
}

func TestCommentSuggestDryRunPrintsTheInputAndSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Dry: true}
	if err := suggest(t, x, "--artifact", "DSP-1/artifact/plan-md", "--quote", "old", "--replace-with", "new", "--occurrence", "0"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 0 {
		t.Fatalf("a dry run sent %v", x.Names())
	}
	var input map[string]any
	if err := json.Unmarshal(x.Printed[0].Body, &input); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"artifact": "DSP-1/artifact/plan-md", "quote": "old", "replace_with": "new", "occurrence": float64(0)}; !reflect.DeepEqual(input, want) {
		t.Fatalf("dry run %v; want %v", input, want)
	}
}
