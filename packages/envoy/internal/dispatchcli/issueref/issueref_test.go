package issueref

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func refusal(t *testing.T, err error) (int, clikit.Problem) {
	t.Helper()
	var refused *clikit.CommandError
	if !errors.As(err, &refused) {
		t.Fatalf("error %v is no command refusal", err)
	}
	return refused.Exit, refused.Problem
}

func linked(keys ...string) cmdtest.Reply {
	items := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		items = append(items, map[string]any{"key": key})
	}
	return cmdtest.JSON(map[string]any{"items": items, "total": len(items), "limit": 50, "offset": 0})
}

func TestDefaultTakesTheIssueThatLegionIssueNames(t *testing.T) {
	for _, tc := range []struct{ env, repo, want string }{
		{"LEGION-3", "", "LEGION-3"},
		{"LEGION-3", "owner/repo", "LEGION-3"},
		{"acme/site#8", "", "acme/site#8"},
		{"Owner/Repo.git#42", "other/place", "owner/repo#42"},
		{"41", "owner/repo", "owner/repo#41"},
	} {
		x := &cmdtest.Exec{Env: map[string]string{"LEGION_ISSUE": tc.env}, Repo: tc.repo}
		got, err := Default(context.Background(), x)
		if err != nil || got != tc.want || len(x.Calls) != 0 {
			t.Errorf("LEGION_ISSUE=%q in repository %q: Default() = %q, %v with steps %v, want %q", tc.env, tc.repo, got, err, x.Names(), tc.want)
		}
	}
}

func TestDefaultRefusesAMissingOrMalformedLegionIssue(t *testing.T) {
	const form = "LEGION_ISSUE must be a native issue key (e.g. LEGION-3), an external owner/repo#n reference, or a bare positive issue number"
	for _, tc := range []struct{ env, repo, want string }{
		{"", "owner/repo", "issue is required; supply issue or set LEGION_ISSUE"},
		{"owner/repo#0", "owner/repo", form},
		{"legion-3", "owner/repo", form},
		{"x-y", "owner/repo", form},
		{"0", "owner/repo", form},
		{"4", "", "issue is required; LEGION_ISSUE needs a GitHub repository in cwd"},
	} {
		x := &cmdtest.Exec{Env: map[string]string{"LEGION_ISSUE": tc.env}, Repo: tc.repo}
		got, err := Default(context.Background(), x)
		if err == nil {
			t.Errorf("LEGION_ISSUE=%q: Default() = %q, want the refusal %q", tc.env, got, tc.want)
			continue
		}
		exit, p := refusal(t, err)
		if exit != clikit.BadUsage || !slices.Equal(p.Problems, []string{tc.want}) || len(x.Calls) != 0 {
			t.Errorf("LEGION_ISSUE=%q: exit %d problems %q steps %v, want exit 2 and %q", tc.env, exit, p.Problems, x.Names(), tc.want)
		}
	}
}

func TestKeySendsNoRequestForANativeKey(t *testing.T) {
	x := &cmdtest.Exec{}
	got, err := Key(context.Background(), x, "resolve-issue", "DSP-9")
	if err != nil || got != "DSP-9" || len(x.Calls) != 0 {
		t.Fatalf("Key() = %q, %v with steps %v", got, err, x.Names())
	}
}

func TestKeyAsksTheStepItIsGivenForTheIssueLinkedToAReference(t *testing.T) {
	for _, step := range []string{"resolve-issue", "list-issue-by-reference"} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{step: {linked("DSP-9")}}}
		got, err := Key(context.Background(), x, step, "owner/repo#12")
		if err != nil || got != "DSP-9" {
			t.Fatalf("Key(%s) = %q, %v", step, got, err)
		}
		if !slices.Equal(x.Names(), []string{step}) || x.Calls[0].In.Path != nil || x.Calls[0].In.Body != nil ||
			!reflect.DeepEqual(x.Calls[0].In.Query, url.Values{"ref": {"owner/repo#12"}}) {
			t.Fatalf("Key(%s) sent %+v", step, x.Calls)
		}
	}
}

func TestKeyRefusesAReferenceLinkedToNoIssueOrToMany(t *testing.T) {
	for _, tc := range []struct {
		reply  cmdtest.Reply
		code   string
		status int
		detail string
	}{
		{linked(), "ISSUE_NOT_FOUND", http.StatusNotFound, "no Dispatch issue is linked to acme/site#12"},
		{linked("DSP-9", "DSP-3"), "AMBIGUOUS_ISSUE_REF", http.StatusBadRequest, `external issue reference "acme/site#12" is linked to multiple Dispatch issues: DSP-3, DSP-9`},
	} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"resolve-issue": {tc.reply}}}
		got, err := Key(context.Background(), x, "resolve-issue", "acme/site#12")
		if err == nil {
			t.Fatalf("Key() = %q, want %s", got, tc.code)
		}
		exit, p := refusal(t, err)
		if exit != clikit.Failed || p.Code != tc.code || p.Status != tc.status || p.Detail != tc.detail || p.Applied != clikit.AppliedNo {
			t.Errorf("%s: exit %d problem %+v", tc.code, exit, p)
		}
	}
}

func TestKeyPassesOnAFailedLookup(t *testing.T) {
	failed := &dispatchclient.Error{Problem: dispatchwire.Problem{Status: http.StatusForbidden, Code: "FORBIDDEN", Detail: "no"}}
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"resolve-issue": {{Err: failed}}}}
	if _, err := Key(context.Background(), x, "resolve-issue", "acme/site#12"); !errors.Is(err, failed) {
		t.Fatalf("Key() error %v, want the lookup's own %v", err, failed)
	}
}

func TestExistingKeySaysHowToCreateAnIssueForAnUnlinkedReference(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-issue-by-reference": {linked()}}}
	_, err := ExistingKey(context.Background(), x, "list-issue-by-reference", "acme/site#7")
	exit, p := refusal(t, err)
	want := "no Dispatch issue is linked to acme/site#7; create it first with dispatch issue create --external acme/site#7 --project <key> --title <title>"
	if exit != clikit.Failed || p.Code != "ISSUE_NOT_FOUND" || p.Detail != want {
		t.Fatalf("exit %d problem %+v", exit, p)
	}
	x = &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-issue-by-reference": {linked("DSP-3")}}}
	if got, err := ExistingKey(context.Background(), x, "list-issue-by-reference", "acme/site#7"); err != nil || got != "DSP-3" {
		t.Fatalf("ExistingKey() = %q, %v", got, err)
	}
	x = &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-issue-by-reference": {linked("DSP-3", "DSP-1")}}}
	_, err = ExistingKey(context.Background(), x, "list-issue-by-reference", "acme/site#7")
	if _, p := refusal(t, err); p.Code != "AMBIGUOUS_ISSUE_REF" {
		t.Fatalf("problem %+v, want AMBIGUOUS_ISSUE_REF", p)
	}
}
