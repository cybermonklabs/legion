package artifactcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const (
	checkSpecID         = "0c0c0c0c-0000-4000-8000-000000000001"
	checkVerificationID = "0c0c0c0c-0000-4000-8000-000000000002"
	checkNotesID        = "0c0c0c0c-0000-4000-8000-000000000003"
	checkThreeSentences = "it has 3 sentences, and a statement has one or two"
	checkLongSentence   = `a sentence has 26 words, and a sentence has at most 25: "Dispatch refuses a write of the whole text"`
	checkUnreadLine     = "Dispatch cannot read spec.md version 1 of DSP-3, an approved document under the root, so no rule compared its texts."
	checkSessionLine    = "session: One conversation of an agent, with its id, in which the agent does its work. (terms.md version 3 of DSP-1)"
	checkLeaseLine      = "lease: The time for which a session holds an issue. (spec.md version 2 of DSP-2)"
)

var (
	checkSession = map[string]any{"term": "session", "definition": "One conversation of an agent, with its id, in which the agent does its work.", "document": "terms.md", "version": 3, "issue": "DSP-1"}
	checkLease   = map[string]any{"term": "lease", "definition": "The time for which a session holds an issue.", "document": "spec.md", "version": 2, "issue": "DSP-2"}
	checkUnread  = map[string]any{"document": "spec.md", "artifact_id": checkNotesID, "issue": "DSP-3", "version": 1, "line": checkUnreadLine}
)

func checkRunLeaf(t *testing.T, x *cmdtest.Exec, words ...string) error {
	t.Helper()
	cmd, c := artifactCheck()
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
	decl, ok := tools.Lookup(c.Tool)
	if !ok {
		t.Fatalf("no declaration %s", c.Tool)
	}
	for _, name := range x.Names() {
		if !slices.ContainsFunc(decl.Steps, func(s tools.Step) bool { return s.Name == name }) {
			t.Errorf("%s sent the step %q, which its declaration lacks", c.Tool, name)
		}
	}
	return err
}

func checkRaw(body string) cmdtest.Reply {
	return cmdtest.Reply{Status: http.StatusOK, Body: []byte(body)}
}

func checkPage(rows ...string) cmdtest.Reply {
	return checkRaw(`{"items":[` + strings.Join(rows, ",") + `],"total":` + strconv.Itoa(len(rows)) + `}`)
}

func checkRow(id, issue, slug, name, role string, primary bool) string {
	b, err := json.Marshal(map[string]any{
		"id": id, "slug": slug, "name": name, "primary": primary, "role": role, "issue_key": issue,
		"project": "DSP", "session_id": nil, "kind": "doc", "latest_version": 3,
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func checkSpecRow(id, issue string) string { return checkRow(id, issue, "spec", "spec.md", "", true) }

func checkVerificationRow() string {
	return checkRow(checkVerificationID, "DSP-1", "verification-md", "verification.md", "verification", false)
}

func checkNotesRow(id, issue string) string {
	return checkRow(id, issue, "notes-md", "notes.md", "", false)
}

func checkIssueReply(rows ...string) cmdtest.Reply {
	return checkRaw(`{"key":"DSP-1","primary_artifact_id":"` + checkSpecID + `","artifacts":[` + strings.Join(rows, ",") + `]}`)
}

func checkFormOf(id, name string, version int, scope string, texts map[string]int, lines ...string) map[string]any {
	inScope := scope == "covered" || scope == "list"
	var root any = "DSP-1"
	if scope == "no_root" || scope == "outside" {
		root = nil
	}
	counts := map[string]int{"statement": 0, "claim": 0, "procedure": 0, "failing_example": 0, "name": 0, "purpose": 0, "definition": 0}
	for kind, count := range texts {
		counts[kind] = count
	}
	findings := []map[string]any{}
	for i := range lines {
		findings = append(findings, map[string]any{
			"document": name, "artifact_id": id, "version": version, "node": fmt.Sprintf("node-%d", i+1), "kind": "statement",
			"where": fmt.Sprintf("%s version %d", name, version), "rule": "sentences", "detail": checkThreeSentences,
		})
	}
	return map[string]any{
		"artifact_id": id, "name": name, "version": version, "in_scope": inScope, "scope": scope, "plays": "spec", "root": root,
		"texts": counts, "findings": findings, "findings_total": len(lines), "finding_lines": lines, "terms": []any{}, "unread": []any{},
		"refuses_approval": inScope && len(lines) > 0,
	}
}

func checkForm(id, name string, version int, scope string, texts map[string]int, lines ...string) cmdtest.Reply {
	return cmdtest.JSON(checkFormOf(id, name, version, scope, texts, lines...))
}

func checkRefusal(status int, code, detail string) cmdtest.Reply {
	return cmdtest.Reply{Err: &dispatchclient.Error{
		Problem: dispatchwire.Problem{Status: status, Code: code, Detail: detail, Error: detail},
		Outcome: dispatchclient.NotApplied, Sent: true,
	}}
}

func checkNoVersion() cmdtest.Reply {
	return checkRefusal(http.StatusConflict, "NO_VERSION", "The document has no settled version yet to review, approve or read.")
}

func checkAssertCalls(t *testing.T, x *cmdtest.Exec, want ...string) {
	t.Helper()
	if got := x.Names(); !slices.Equal(got, want) {
		t.Fatalf("steps = %q, want %q", got, want)
	}
}

func checkPrinted(t *testing.T, x *cmdtest.Exec) cmdtest.Printed {
	t.Helper()
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want 1", len(x.Printed))
	}
	return x.Printed[0]
}

func checkAssertLines(t *testing.T, x *cmdtest.Exec, want ...string) {
	t.Helper()
	if got := strings.Split(checkPrinted(t, x).Text, "\n"); !slices.Equal(got, want) {
		t.Fatalf("lines =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func checkAssertExit(t *testing.T, err error, want int) {
	t.Helper()
	var exit dispatchcli.ExitCode
	switch {
	case want == 0 && err != nil:
		t.Fatalf("err = %v, want exit 0", err)
	case want != 0 && (!errors.As(err, &exit) || int(exit) != want):
		t.Fatalf("err = %v, want exit %d after the print", err, want)
	}
}

func checkAssertBody(t *testing.T, x *cmdtest.Exec, want string) {
	t.Helper()
	if got := string(checkPrinted(t, x).Body); got != want {
		t.Fatalf("json = %s\nwant   %s", got, want)
	}
}

func TestCheckCleanDocumentExitsZeroWithNoFinding(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-issue":            {checkIssueReply(checkSpecRow(checkSpecID, "DSP-1"))},
		"read-removed-artifact": {checkRaw(checkSpecRow(checkSpecID, "DSP-1"))},
		"read-spec-form":        {checkForm(checkSpecID, "spec.md", 3, "covered", map[string]int{"statement": 1})},
	}}
	err := checkRunLeaf(t, x, "DSP-1/spec@v3")
	checkAssertExit(t, err, 0)
	checkAssertCalls(t, x, "read-issue", "read-removed-artifact", "read-spec-form")
	form := x.Calls[2].In
	if form.Path["id"] != checkSpecID || form.Query.Get("version") != "3" {
		t.Errorf("read-spec-form sent %v and %v, want the spec at version 3", form.Path, form.Query)
	}
	checkAssertLines(t, x, "Dispatch read the form of 1 statement, 0 claims, 0 purposes and 0 definitions: no text breaks it.")
	checkAssertBody(t, x, `{"issue":"DSP-1","artifact":"`+checkSpecID+`","version":3,"scope":"covered","refuses_approval":false,"findings_total":0,"findings":[]}`)
}

func TestCheckTwoFindingsExitThreeWithBothOnStdout(t *testing.T) {
	first := "- statement ship-at-head in spec.md version 2: " + checkThreeSentences + "."
	second := "- statement one-write in spec.md version 2: " + checkLongSentence + "."
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-removed-artifact": {checkRaw(checkSpecRow(checkSpecID, "DSP-1"))},
		"read-spec-form":        {checkForm(checkSpecID, "spec.md", 2, "covered", map[string]int{"statement": 3}, first, second)},
	}}
	err := checkRunLeaf(t, x, checkSpecID+"@v2")
	checkAssertExit(t, err, checkFindingsExit)
	checkAssertCalls(t, x, "read-removed-artifact", "read-spec-form")
	if got := x.Calls[1].In.Query.Get("version"); got != "2" {
		t.Errorf("read-spec-form sent version %q, want 2", got)
	}
	checkAssertLines(t, x, first, second)
	var body struct {
		Issue           string            `json:"issue"`
		RefusesApproval bool              `json:"refuses_approval"`
		FindingsTotal   int               `json:"findings_total"`
		Findings        []json.RawMessage `json:"findings"`
	}
	if err := json.Unmarshal(checkPrinted(t, x).Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Issue != "DSP-1" || !body.RefusesApproval || body.FindingsTotal != 2 || len(body.Findings) != 2 {
		t.Errorf("json = %s, want DSP-1 with two findings that refuse approval", checkPrinted(t, x).Body)
	}
}

func TestCheckScopeLinesSayWhyNothingIsRefused(t *testing.T) {
	finding := "- statement ship-at-head in spec.md version 2: " + checkThreeSentences + "."
	for _, tc := range []struct {
		scope, line string
	}{
		{"no_root", "This server names no root of The Spec, so Dispatch refuses no approval request for its form."},
		{"outside", "spec.md is not under a root of The Spec, so Dispatch refuses no approval request of it for its form."},
		{"not_spec", "spec.md is not the spec or the Verification document of its issue, so Dispatch refuses no approval request of it for its form."},
		{"root", "spec.md belongs to a root of The Spec, so Dispatch refuses no approval request of it for its form."},
	} {
		t.Run(tc.scope+" with a finding", func(t *testing.T) {
			x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
				"read-issue":            {checkIssueReply(checkSpecRow(checkSpecID, "DSP-1"))},
				"read-removed-artifact": {checkRaw(checkSpecRow(checkSpecID, "DSP-1"))},
				"read-spec-form":        {checkForm(checkSpecID, "spec.md", 2, tc.scope, map[string]int{"statement": 1}, finding)},
			}}
			err := checkRunLeaf(t, x, "DSP-1/spec@v2")
			checkAssertExit(t, err, checkFindingsExit)
			checkAssertLines(t, x, tc.line, "The findings below are for you to read.", finding)
		})
	}
	t.Run("no_root with no finding", func(t *testing.T) {
		form := checkFormOf(checkSpecID, "spec.md", 2, "no_root", map[string]int{"statement": 2})
		form["unread"] = []any{checkUnread}
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
			"read-issue":            {checkIssueReply(checkSpecRow(checkSpecID, "DSP-1"))},
			"read-removed-artifact": {checkRaw(checkSpecRow(checkSpecID, "DSP-1"))},
			"read-spec-form":        {cmdtest.JSON(form)},
		}}
		err := checkRunLeaf(t, x, "DSP-1/spec@v2")
		checkAssertExit(t, err, 0)
		checkAssertLines(t, x,
			"This server names no root of The Spec, so Dispatch refuses no approval request for its form.",
			"Dispatch read the form of 2 statements, 0 claims, 0 purposes and 0 definitions: no text breaks it.",
			checkUnreadLine)
	})
}

func TestCheckRefusalOrNoAnswerExitsOneAndPrintsNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ref     string
		replies map[string][]cmdtest.Reply
		step    string
		reply   cmdtest.Reply
	}{
		{"refused 403 on the document", "DSP-1/spec@v3", map[string][]cmdtest.Reply{
			"read-issue":            {checkIssueReply(checkSpecRow(checkSpecID, "DSP-1"))},
			"read-removed-artifact": {checkRaw(checkSpecRow(checkSpecID, "DSP-1"))},
		}, "read-spec-form", checkRefusal(http.StatusForbidden, "FORBIDDEN", "The caller may not read this document.")},
		{"no answer on the document", "DSP-1/spec@v3", map[string][]cmdtest.Reply{
			"read-issue":            {checkIssueReply(checkSpecRow(checkSpecID, "DSP-1"))},
			"read-removed-artifact": {checkRaw(checkSpecRow(checkSpecID, "DSP-1"))},
		}, "read-spec-form", checkRefusal(http.StatusBadGateway, "TRANSPORT", "Dispatch did not answer: connection refused")},
		{"a document with no settled version", checkSpecID, map[string][]cmdtest.Reply{
			"read-removed-artifact": {checkRaw(checkSpecRow(checkSpecID, "DSP-1"))},
		}, "read-spec-form", checkNoVersion()},
		{"refused 403 on an issue", "DSP-1", nil, "read-issue", checkRefusal(http.StatusForbidden, "FORBIDDEN", "The caller may not read DSP-1.")},
		{"no answer on an issue", "DSP-1", nil, "read-issue", checkRefusal(http.StatusBadGateway, "TRANSPORT", "Dispatch did not answer: connection refused")},
		{"an issue that does not exist under --root", "DSP-999", nil, "read-root-issue", checkRefusal(http.StatusNotFound, "ISSUE_NOT_FOUND", "not found")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := map[string][]cmdtest.Reply{tc.step: {tc.reply}}
			for step, rs := range tc.replies {
				replies[step] = rs
			}
			x := &cmdtest.Exec{Replies: replies}
			words := []string{tc.ref}
			if tc.step == "read-root-issue" {
				words = []string{"--root", tc.ref}
			}
			err := checkRunLeaf(t, x, words...)
			var exit dispatchcli.ExitCode
			if !errors.Is(err, tc.reply.Err) || errors.As(err, &exit) {
				t.Fatalf("err = %v, want the answer of %s, which exits 1", err, tc.step)
			}
			if len(x.Printed) != 0 {
				t.Fatalf("printed %#v on stdout, want nothing", x.Printed)
			}
			if names := x.Names(); names[len(names)-1] != tc.step {
				t.Fatalf("steps = %q, want the last to be %s", names, tc.step)
			}
		})
	}
}

func TestCheckUsageErrorsSendNoRequest(t *testing.T) {
	for _, tc := range []struct {
		name  string
		words []string
		env   map[string]string
		repo  string
		want  string
	}{
		{"the old --version", []string{"DSP-1/spec", "--version", "3"}, nil, "", "--version"},
		{"the old --artifact", []string{"DSP-1", "--artifact", "spec.md"}, nil, "", "--artifact"},
		{"a bad REF", []string{"not a ref"}, nil, "", "is not a document reference"},
		{"two REFs", []string{"DSP-1/spec", "DSP-1/plan"}, nil, "", ""},
		{"a version on an issue", []string{"DSP-1@v3"}, nil, "", "DSP-1/spec@v3"},
		{"--root with --terms", []string{"--root", "DSP-1", "--terms"}, nil, "", "--root walks every issue under one root, and --terms lists the terms of one document: give one of them, as in dispatch artifact check --root KEY."},
		{"--root with a REF", []string{"DSP-1/spec", "--root", "DSP-1"}, nil, "", `--root walks every issue under the root that it names, so it takes no REF "DSP-1/spec": dispatch artifact check --root KEY.`},
		{"--root with an issue REF", []string{"DSP-2", "--root", "DSP-1"}, nil, "", `so it takes no REF "DSP-2"`},
		{"--root naming a document", []string{"--root", "DSP-1/spec"}, nil, "", `--root takes the issue KEY of the root, not "DSP-1/spec": dispatch artifact check --root KEY.`},
		{"--root naming an issue with a version", []string{"--root", "DSP-1@v3"}, nil, "", `not "DSP-1@v3"`},
		{"--root naming no reference", []string{"--root", "not a ref"}, nil, "", `not "not a ref"`},
		{"--root with an empty value", []string{"--root="}, map[string]string{"LEGION_ISSUE": "DSP-1"}, "", "--root needs the issue KEY of the root: dispatch artifact check --root KEY."},
		{"--root with no value", []string{"--root"}, map[string]string{"LEGION_ISSUE": "DSP-1"}, "", "--root"},
		{"the old --root after REF", []string{"DSP-1", "--root"}, nil, "", "--root"},
		{"no REF and no LEGION_ISSUE", nil, nil, "", "LEGION_ISSUE"},
		{"a LEGION_ISSUE that is no issue", nil, map[string]string{"LEGION_ISSUE": "DSP-1/spec"}, "", "LEGION_ISSUE must be"},
		{"a bare LEGION_ISSUE with no repository", nil, map[string]string{"LEGION_ISSUE": "41"}, "", "GitHub repository"},
		{"a file of an agent", []string{"agent/s-1/artifact/notes-md"}, nil, "", "file of an agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Env: tc.env, Repo: tc.repo}
			err := checkRunLeaf(t, x, tc.words...)
			var refusal *clikit.CommandError
			if !errors.As(err, &refusal) || refusal.Exit != clikit.BadUsage {
				t.Fatalf("err = %v, want a usage refusal (exit 2)", err)
			}
			said := strings.Join(append([]string{refusal.Problem.Detail}, refusal.Problem.Problems...), "\n")
			if !strings.Contains(said, tc.want) {
				t.Errorf("refusal %q does not name %q", said, tc.want)
			}
			if len(x.Calls) != 0 || len(x.Printed) != 0 || len(x.RawCalls) != 0 {
				t.Fatalf("a usage refusal sent %q and printed %d results", x.Names(), len(x.Printed))
			}
		})
	}
}

func TestCheckOneDocumentWithNoVersionChecksTheNewest(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-issue":            {checkIssueReply(checkSpecRow(checkSpecID, "DSP-1"))},
		"read-removed-artifact": {checkRaw(checkSpecRow(checkSpecID, "DSP-1"))},
		"read-spec-form":        {checkForm(checkSpecID, "spec.md", 4, "covered", nil)},
	}}
	err := checkRunLeaf(t, x, "DSP-1/spec")
	checkAssertExit(t, err, 0)
	checkAssertCalls(t, x, "read-issue", "read-removed-artifact", "read-spec-form")
	if form := x.Calls[2].In; form.Path["id"] != checkSpecID || form.Query.Has("version") {
		t.Errorf("read-spec-form sent %v and %v, want the spec with no version, so Dispatch reads its newest", form.Path, form.Query)
	}
	checkAssertLines(t, x, "Dispatch found no text of The Spec in spec.md version 4, so it decided nothing about its form.")
	checkAssertBody(t, x, `{"issue":"DSP-1","artifact":"`+checkSpecID+`","version":4,"scope":"covered","refuses_approval":false,"findings_total":0,"findings":[]}`)
}

func TestCheckRootListsEachIssueAndDocumentUnderTheRoot(t *testing.T) {
	const (
		spec2 = "0d0d0d0d-0000-4000-8000-000000000002"
		notes = "0d0d0d0d-0000-4000-8000-000000000003"
		spec4 = "0d0d0d0d-0000-4000-8000-000000000004"
	)
	x := &cmdtest.Exec{Env: map[string]string{"LEGION_ISSUE": "DSP-5"}, Replies: map[string][]cmdtest.Reply{
		"read-root-issue": {checkRaw(`{"key":"DSP-1"}`)},
		"list-child-issue": {
			checkPage(`{"key":"DSP-2","title":"The queue","status":"todo","parent":"DSP-1"}`, `{"key":"DSP-3","title":"Notes","status":"todo","parent":"DSP-1"}`),
			checkPage(),
			checkPage(`{"key":"DSP-4","title":"The lease","status":"in_progress","parent":"DSP-3"}`),
			checkPage(),
		},
		"list-child-artifact": {
			checkPage(checkSpecRow(spec2, "DSP-2")),
			checkPage(checkNotesRow(notes, "DSP-3")),
			checkPage(checkSpecRow(spec4, "DSP-4")),
		},
		"read-spec-form": {
			checkForm(spec2, "spec.md", 3, "covered", map[string]int{"statement": 2}),
			checkForm(spec4, "spec.md", 1, "covered", map[string]int{"statement": 1}, "- statement ship-at-head in spec.md version 1: "+checkThreeSentences+"."),
		},
	}}
	err := checkRunLeaf(t, x, "--root", "DSP-1")
	checkAssertExit(t, err, 0)
	checkAssertCalls(t, x, "read-root-issue", "list-child-issue", "list-child-artifact", "read-spec-form", "list-child-issue",
		"list-child-artifact", "list-child-issue", "list-child-artifact", "read-spec-form", "list-child-issue")
	if root := x.Calls[0].In; root.Path["key"] != "DSP-1" || root.Query.Get("exclude") != "artifacts" {
		t.Errorf("read-root-issue sent %v and %v, want DSP-1 with exclude=artifacts", root.Path, root.Query)
	}
	if list := x.Calls[1].In.Query; list.Get("parent") != "DSP-1" || list.Get("limit") != "200" || list.Has("offset") {
		t.Errorf("list-child-issue sent %v, want parent=DSP-1 and the first page of 200", list)
	}
	if list := x.Calls[2].In.Query; list.Get("limit") != "200" || list.Has("offset") {
		t.Errorf("list-child-artifact sent %v, want the first page of 200", list)
	}
	if key := x.Calls[2].In.Path["key"]; key != "DSP-2" {
		t.Errorf("list-child-artifact read %q, want DSP-2", key)
	}
	checkAssertLines(t, x,
		"DSP-2 [todo] The queue: 2 statements, 0 claims, 0 purposes and 0 definitions, with 0 findings.",
		"  spec.md version 3 (scope covered): 2 statements, 0 claims, 0 purposes and 0 definitions, with 0 findings.",
		"DSP-3 [todo] Notes: no spec and no Verification document.",
		"  DSP-4 [in_progress] The lease: 1 statement, 0 claims, 0 purposes and 0 definitions, with 1 finding.",
		"    spec.md version 1 (scope covered): 1 statement, 0 claims, 0 purposes and 0 definitions, with 1 finding.",
		"Dispatch read 3 issues and 2 documents under DSP-1.")
	checkAssertBody(t, x, `{"root":"DSP-1","issues":3,"documents":2,"findings":1}`)
}

func TestCheckRootWithNoChildSaysItFoundNoIssue(t *testing.T) {
	for _, tc := range []struct {
		name, root string
		extra      []string
	}{
		{"a native key", "dsp-9", nil},
		{"an external reference", "acme/site#41", []string{"resolve-issue"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Env: map[string]string{"LEGION_ISSUE": "DSP-5"}, Replies: map[string][]cmdtest.Reply{
				"resolve-issue":    {checkPage(`{"key":"DSP-9"}`)},
				"read-root-issue":  {checkRaw(`{"key":"DSP-9"}`)},
				"list-child-issue": {checkPage()},
			}}
			err := checkRunLeaf(t, x, "--root", tc.root)
			checkAssertExit(t, err, 0)
			checkAssertCalls(t, x, append(tc.extra, "read-root-issue", "list-child-issue")...)
			if tc.extra != nil {
				if got := x.Calls[0].In.Query.Get("ref"); got != tc.root {
					t.Errorf("resolve-issue sent ref=%q, want %s", got, tc.root)
				}
			}
			if key := x.Calls[len(tc.extra)].In.Path["key"]; key != "DSP-9" {
				t.Errorf("read-root-issue read %q, want DSP-9, the root that --root names", key)
			}
			checkAssertLines(t, x, "Dispatch found no issue under DSP-9, so it read no document.")
			checkAssertBody(t, x, `{"root":"DSP-9","issues":0,"documents":0,"findings":0}`)
		})
	}
}

func TestCheckTermsPrintTheListAndExitZero(t *testing.T) {
	finding := "- statement ship-at-head in spec.md version 2: " + checkThreeSentences + "."
	t.Run("of one document", func(t *testing.T) {
		form := checkFormOf(checkSpecID, "spec.md", 2, "covered", map[string]int{"statement": 1}, finding)
		form["terms"] = []any{checkLease, checkSession}
		form["unread"] = []any{checkUnread}
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
			"read-issue":            {checkIssueReply(checkSpecRow(checkSpecID, "DSP-1"))},
			"read-removed-artifact": {checkRaw(checkSpecRow(checkSpecID, "DSP-1"))},
			"read-spec-form":        {cmdtest.JSON(form)},
		}}
		err := checkRunLeaf(t, x, "DSP-1/spec@v2", "--terms")
		checkAssertExit(t, err, 0)
		checkAssertCalls(t, x, "read-issue", "read-removed-artifact", "read-spec-form")
		checkAssertLines(t, x, checkUnreadLine, "The list of terms of DSP-1 holds 2 terms:", checkLeaseLine, checkSessionLine)
		var body struct {
			Root   string           `json:"root"`
			Terms  []map[string]any `json:"terms"`
			Unread []map[string]any `json:"unread"`
		}
		if err := json.Unmarshal(checkPrinted(t, x).Body, &body); err != nil {
			t.Fatal(err)
		}
		if body.Root != "DSP-1" || len(body.Terms) != 2 || body.Terms[1]["term"] != "session" || len(body.Unread) != 1 || body.Unread[0]["issue"] != "DSP-3" {
			t.Errorf("json = %s, want the root, both terms and the unread version as Dispatch answers them", checkPrinted(t, x).Body)
		}
	})
	t.Run("of an issue, from its first document with a version", func(t *testing.T) {
		form := checkFormOf(checkVerificationID, "verification.md", 1, "covered", map[string]int{"claim": 1}, finding)
		form["terms"] = []any{checkSession}
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
			"read-issue":     {checkIssueReply(checkSpecRow(checkSpecID, "DSP-1"), checkVerificationRow())},
			"read-spec-form": {checkNoVersion(), cmdtest.JSON(form)},
		}}
		err := checkRunLeaf(t, x, "DSP-1", "--terms")
		checkAssertExit(t, err, 0)
		checkAssertCalls(t, x, "read-issue", "read-spec-form", "read-spec-form")
		checkAssertLines(t, x, "spec.md has no version yet, so Dispatch read no text in it.", "The list of terms of DSP-1 holds 1 term:", checkSessionLine)
	})
	for _, tc := range []struct {
		scope, line string
	}{
		{"no_root", "This server names no root of The Spec, so it holds no list of terms."},
		{"outside", "spec.md is not under a root of The Spec, so it has no list of terms."},
		{"covered", "The list of terms of DSP-1 holds no term."},
	} {
		t.Run("of a document of scope "+tc.scope+" with no term", func(t *testing.T) {
			x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
				"read-issue":            {checkIssueReply(checkSpecRow(checkSpecID, "DSP-1"))},
				"read-removed-artifact": {checkRaw(checkSpecRow(checkSpecID, "DSP-1"))},
				"read-spec-form":        {checkForm(checkSpecID, "spec.md", 2, tc.scope, map[string]int{"statement": 1})},
			}}
			err := checkRunLeaf(t, x, "DSP-1/spec@v2", "--terms")
			checkAssertExit(t, err, 0)
			checkAssertLines(t, x, tc.line)
		})
	}
}

func TestCheckIssueChecksTheSpecAndTheVerificationDocumentTogether(t *testing.T) {
	head := "Dispatch refuses an approval request of verification.md version 1, because 1 text breaks the form of The Spec."
	line := "- claim v-one in verification.md version 1: " + checkLongSentence + "."
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-issue": {checkIssueReply(checkSpecRow(checkSpecID, "DSP-1"), checkVerificationRow(), checkNotesRow(checkNotesID, "DSP-1"))},
		"read-spec-form": {
			checkForm(checkSpecID, "spec.md", 3, "covered", map[string]int{"statement": 2, "purpose": 1}),
			checkForm(checkVerificationID, "verification.md", 1, "covered", map[string]int{"claim": 1, "procedure": 1}, head, line),
		},
	}}
	err := checkRunLeaf(t, x, "DSP-1")
	checkAssertExit(t, err, checkFindingsExit)
	checkAssertCalls(t, x, "read-issue", "read-spec-form", "read-spec-form")
	if x.Calls[0].In.Path["key"] != "DSP-1" {
		t.Errorf("read-issue read %v, want DSP-1", x.Calls[0].In.Path)
	}
	for i, id := range []string{checkSpecID, checkVerificationID} {
		if form := x.Calls[i+1].In; form.Path["id"] != id || form.Query.Has("version") {
			t.Errorf("read-spec-form %d sent %v and %v, want %s at its newest version", i+1, form.Path, form.Query, id)
		}
	}
	checkAssertLines(t, x,
		"spec.md version 3:",
		"Dispatch read the form of 2 statements, 0 claims, 1 purpose and 0 definitions: no text breaks it.",
		"verification.md version 1:",
		head, line)
	var body struct {
		Issue     string `json:"issue"`
		Documents []struct {
			Artifact      string `json:"artifact"`
			FindingsTotal int    `json:"findings_total"`
		} `json:"documents"`
	}
	if err := json.Unmarshal(checkPrinted(t, x).Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Issue != "DSP-1" || len(body.Documents) != 2 || body.Documents[0].Artifact != checkSpecID || body.Documents[1].FindingsTotal != 2 {
		t.Errorf("json = %s, want both documents of DSP-1", checkPrinted(t, x).Body)
	}
}

func TestCheckIssueNamesADocumentWithNoVersionAndReadsTheNext(t *testing.T) {
	for _, tc := range []struct {
		name  string
		words []string
		env   map[string]string
		repo  string
		extra []string
	}{
		{"by its key", []string{"DSP-1"}, nil, "", nil},
		{"from LEGION_ISSUE", nil, map[string]string{"LEGION_ISSUE": "DSP-1"}, "", nil},
		{"from a bare LEGION_ISSUE and the repository", nil, map[string]string{"LEGION_ISSUE": "41"}, "acme/site", []string{"resolve-issue"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Env: tc.env, Repo: tc.repo, Replies: map[string][]cmdtest.Reply{
				"resolve-issue":  {checkPage(`{"key":"DSP-1"}`)},
				"read-issue":     {checkIssueReply(checkSpecRow(checkSpecID, "DSP-1"), checkVerificationRow())},
				"read-spec-form": {checkNoVersion(), checkForm(checkVerificationID, "verification.md", 1, "covered", map[string]int{"claim": 1})},
			}}
			err := checkRunLeaf(t, x, tc.words...)
			checkAssertExit(t, err, 0)
			checkAssertCalls(t, x, append(tc.extra, "read-issue", "read-spec-form", "read-spec-form")...)
			if tc.extra != nil {
				if got := x.Calls[0].In.Query.Get("ref"); got != "acme/site#41" {
					t.Errorf("resolve-issue sent ref=%q, want acme/site#41", got)
				}
			}
			checkAssertLines(t, x,
				"spec.md has no version yet, so Dispatch read no text in it.",
				"verification.md version 1:",
				"Dispatch read the form of 0 statements, 1 claim, 0 purposes and 0 definitions: no text breaks it.")
		})
	}
	t.Run("an issue with no spec and no Verification document", func(t *testing.T) {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
			"read-issue": {checkRaw(`{"key":"DSP-1","primary_artifact_id":"","artifacts":[` + checkNotesRow(checkNotesID, "DSP-1") + `]}`)},
		}}
		err := checkRunLeaf(t, x, "DSP-1")
		checkAssertExit(t, err, 0)
		checkAssertCalls(t, x, "read-issue")
		checkAssertLines(t, x, "DSP-1 has no spec and no Verification document, so Dispatch read no document.")
		checkAssertBody(t, x, `{"issue":"DSP-1","documents":[]}`)
	})
}

func TestCheckDryRunPrintsTheParsedInputAndSendsNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		words []string
		env   map[string]string
		want  string
	}{
		{"one document", []string{"DSP-1/spec@v3"}, nil, "{\n  \"ref\": \"DSP-1/spec@v3\"\n}"},
		{"a root", []string{"--root", "DSP-1"}, nil, "{\n  \"root\": \"DSP-1\"\n}"},
		{"the terms of LEGION_ISSUE", []string{"--terms"}, map[string]string{"LEGION_ISSUE": "DSP-1"}, "{\n  \"ref\": \"DSP-1\",\n  \"terms\": true\n}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Dry: true, Env: tc.env}
			err := checkRunLeaf(t, x, tc.words...)
			checkAssertExit(t, err, 0)
			if len(x.Calls) != 0 {
				t.Fatalf("a dry run sent %q", x.Names())
			}
			if p := checkPrinted(t, x); p.Kind != clikit.Composite || p.Text != tc.want {
				t.Errorf("dry run printed %q as %s, want %q", p.Text, p.Kind, tc.want)
			}
		})
	}
}

func TestCheckDeclaresExitThreeAndNoWrite(t *testing.T) {
	cmd, c := artifactCheck()
	if c.Tool != "dispatch_spec_form" || cmd.Name() != "check" || c.DryRunReads {
		t.Fatalf("leaf %q runs %q with DryRunReads %v, want check on dispatch_spec_form with no read in a dry run", cmd.Name(), c.Tool, c.DryRunReads)
	}
	if !slices.ContainsFunc(c.Declaration.ExitCodes, func(e clikit.Exit) bool { return e.Code == 3 && e.Meaning != "" }) {
		t.Errorf("exit codes = %v, want exit 3 with its meaning", c.Declaration.ExitCodes)
	}
	if c.Declaration.Marks.Writes {
		t.Error("the check is marked as a write")
	}
	decl, ok := tools.Lookup(c.Tool)
	if !ok {
		t.Fatalf("no declaration %s", c.Tool)
	}
	for _, step := range decl.Steps {
		if step.Writes {
			t.Errorf("the declaration has the write step %s", step.Name)
		}
	}
}
