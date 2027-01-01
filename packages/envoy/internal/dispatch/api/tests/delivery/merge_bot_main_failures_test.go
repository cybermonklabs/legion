//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotMainFailureRecord(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	record := apitest.CreateInteractionIssue(t, handler, "TEST", "Main failure record", "Existing failure history.\n")
	fixIssue := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Owner of the tested package", "spec": "Package owner.\n",
	}, "alice")
	if fixIssue.Code != http.StatusCreated {
		t.Fatalf("create the fix issue: %d %s", fixIssue.Code, fixIssue.Body.String())
	}
	fix := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, fixIssue)
	ctx := t.Context()
	for key, owner := range map[string]string{record.Key: "fallback@example.test", fix.Key: "fix@example.test"} {
		if _, err := database.Pool.Exec(ctx, `update issues set assignee=$2 where key=$1`, key, owner); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `update issues set claimed_by=$2, claimed_at=now() where key=$1`,
		fix.Key, []byte(`{"kind":"user","id":"fix-holder@example.test"}`)); err != nil {
		t.Fatal(err)
	}

	const repo = "acme/widgets"
	commit := strings.Repeat("a", 40)
	lastChanged := strings.Repeat("b", 40)
	if _, err := database.Pool.Exec(ctx, `insert into pull_request_heads
		(repo,number,head_sha,base_ref,state,issue_key,checked_at,merge_commit_sha,merged_at,attribution_complete)
		values ($1,21,$2,'main','merged',$3,now(),$4,now(),true)`, "acme/Widgets", strings.Repeat("c", 40), fix.Key, lastChanged); err != nil {
		t.Fatal(err)
	}
	lookup := func(_ context.Context, gotRepo, gotCommit, pkg string) (string, error) {
		if gotRepo != repo || gotCommit != commit {
			t.Fatalf("read owner of %s at %s, want %s at %s", gotRepo, gotCommit, repo, commit)
		}
		switch pkg {
		case "pkg":
			return lastChanged, nil
		case "other":
			return strings.Repeat("d", 40), nil
		default:
			t.Fatalf("unexpected package %q", pkg)
			return "", nil
		}
	}

	factory, ok := any(delivery.NewMergeBotTeller(deps)).(interface {
		MainFailureWriter(string, func(context.Context, string, string, string) (string, error)) func(context.Context, string, mergebot.MainFailureBatch, map[string]string) error
	})
	if !ok {
		t.Fatal("the Dispatch merge bot cannot yet write main's failure record")
	}
	write := factory.MainFailureWriter(record.PrimaryArtifactID, lookup)
	staging := mergebot.Staging{Repo: repo, ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7())}
	batch := func(push int) mergebot.MainFailureBatch {
		return mergebot.MainFailureBatch{Run: mergebot.BuildRunRef{Staging: staging.ID, Push: push}, Group: staging.Group, Commit: commit}
	}
	const object = "https://console.cloud.google.com/storage/browser/_details/test-bucket/out/builds/accepted/failed-targets.json;generation=17"
	failures := map[string]string{"//pkg:one_test": object, "//other:two_test": object}
	for range 2 {
		if err := write(ctx, repo, batch(1), failures); err != nil {
			t.Fatal(err)
		}
	}
	got, err := deps.Docs.Text(ctx, record.PrimaryArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Existing failure history.") {
		t.Fatalf("the write removed the rest of the document: %s", got)
	}
	for label, owner := range map[string]string{"//pkg:one_test": "fix-holder@example.test", "//other:two_test": "fallback@example.test"} {
		var found []string
		for line := range strings.Lines(got) {
			if strings.HasPrefix(line, "|") && strings.Contains(line, label) {
				found = append(found, line)
			}
		}
		if len(found) != 1 || !strings.Contains(found[0], owner) || !strings.Contains(found[0], object) || !strings.Contains(found[0], commit) || !strings.Contains(found[0], staging.ID.String()+"/1") {
			t.Fatalf("rows for %s = %v, want one row at %s with its accepted object, staging run, and owner %s", label, found, commit, owner)
		}
	}

	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+record.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close failure record issue: %d %s", closed.Code, closed.Body.String())
	}
	if err := write(ctx, repo, batch(2), failures); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("closed record write error = %v, want a closed issue refusal", err)
	}
	if after, err := deps.Docs.Text(ctx, record.PrimaryArtifactID); err != nil || after != got {
		t.Fatalf("closed document changed: %v\n%s", err, after)
	}
}

func TestMergeBotMainFailureRecordWritesTheConfiguredProjectDocument(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	project := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEAM", "name": "Team"}, "alice")
	if project.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", project.Code, project.Body.String())
	}
	document := testserver.CreateProjectDocument(t, handler, "TEAM", "legion-main-failures.md", "# Existing failure history\n")
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `update projects set default_assignee='project-owner@example.test' where key='TEAM'`); err != nil {
		t.Fatal(err)
	}
	staging := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7())}
	commit := strings.Repeat("a", 40)
	write := delivery.NewMergeBotTeller(deps).MainFailureWriter(document.ID, func(_ context.Context, repo, sha, pkg string) (string, error) {
		if repo != staging.Repo || sha != commit || pkg != "other" {
			t.Fatalf("package read at %s %s %s", repo, sha, pkg)
		}
		return "", nil
	})
	const evidence = "https://example.test/builds/run-1/failed-targets.json"
	for range 2 {
		batch := mergebot.MainFailureBatch{Run: mergebot.BuildRunRef{Staging: staging.ID, Push: 1}, Group: staging.Group, Commit: commit}
		if err := write(ctx, staging.Repo, batch, map[string]string{"//other:example_test": evidence}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := deps.Docs.Text(ctx, document.ID)
	if err != nil {
		t.Fatal(err)
	}
	var row string
	for line := range strings.Lines(got) {
		if strings.HasPrefix(line, "| `//other:example_test` |") {
			row = strings.TrimSpace(line)
			break
		}
	}
	const expectedOwner = "project-owner@example.test"
	hasOwner := strings.HasSuffix(row, "| "+expectedOwner+" |") ||
		strings.HasSuffix(row, "| ["+expectedOwner+"](mailto:"+expectedOwner+") |")
	if strings.Count(got, "`//other:example_test`") != 1 || !strings.Contains(got, "# Existing failure history") ||
		!strings.Contains(row, evidence) || !hasOwner {
		t.Fatalf("project document = %q, want existing history and one failure row with its evidence and the project assignee", got)
	}
}

// A flaky test (R5: it failed, then passed when the bot ran it once more at the same staging
// commit) goes on main's failure document with the second run, the staging commit, the first
// run's accepted failed-target object and the owner of its fix. The package owner is read at the
// staging's base, the commit of main that the group tested on: the person on the issue of the
// merged pull request that last changed the package, else the project's fallback owner.
func TestMergeBotFlakyTestRecord(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	project := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEAM", "name": "Team"}, "alice")
	if project.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", project.Code, project.Body.String())
	}
	document := testserver.CreateProjectDocument(t, handler, "TEAM", "legion-main-failures.md", "# Existing failure history\n")
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `update projects set default_assignee='project-owner@example.test' where key='TEAM'`); err != nil {
		t.Fatal(err)
	}
	fixIssue := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEAM", "title": "Owner of the flaky package", "spec": "Package owner.\n",
	}, "alice")
	if fixIssue.Code != http.StatusCreated {
		t.Fatalf("create the fix issue: %d %s", fixIssue.Code, fixIssue.Body.String())
	}
	fix := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, fixIssue)
	if _, err := database.Pool.Exec(ctx, `update issues set assignee='package-fix@example.test' where key=$1`, fix.Key); err != nil {
		t.Fatal(err)
	}
	staging := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()),
		BaseSHA: strings.Repeat("b", 40), SHA: strings.Repeat("c", 40)}
	lastChanged := strings.Repeat("d", 40)
	if _, err := database.Pool.Exec(ctx, `insert into pull_request_heads
		(repo,number,head_sha,base_ref,state,issue_key,checked_at,merge_commit_sha,merged_at,attribution_complete)
		values ($1,34,$2,'main','merged',$3,now(),$4,now(),true)`, staging.Repo, strings.Repeat("e", 40), fix.Key, lastChanged); err != nil {
		t.Fatal(err)
	}
	write := delivery.NewMergeBotTeller(deps).MainFailureWriter(document.ID, func(_ context.Context, repo, sha, pkg string) (string, error) {
		if repo != staging.Repo || sha != staging.BaseSHA {
			t.Fatalf("package %s read at %s %s, want %s at the staging's base %s", pkg, repo, sha, staging.Repo, staging.BaseSHA)
		}
		switch pkg {
		case "pkg":
			return lastChanged, nil
		case "other":
			return "", nil
		default:
			t.Fatalf("unexpected package %q", pkg)
			return "", nil
		}
	})
	const evidence = "https://example.test/builds/run-1/failed-targets.json"
	flaky := map[string]string{"//pkg:one_test": evidence, "//other:example_test": evidence}
	batch := mergebot.MainFailureBatch{Run: mergebot.BuildRunRef{Staging: staging.ID, Push: 2}, Group: staging.Group, Commit: staging.SHA,
		Flaky: true, FirstRun: 1, BaseSHA: staging.BaseSHA}
	for range 2 {
		if err := write(ctx, staging.Repo, batch, flaky); err != nil {
			t.Fatal(err)
		}
	}
	got, err := deps.Docs.Text(ctx, document.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "# Existing failure history") {
		t.Fatalf("the write removed the rest of the document: %s", got)
	}
	const label = "[Flaky: failed, then passed when run once more]"
	run := staging.Repo + " " + staging.ID.String() + "/2"
	for target, owner := range map[string]string{"//pkg:one_test": "package-fix@example.test", "//other:example_test": "project-owner@example.test"} {
		var rows []string
		for line := range strings.Lines(got) {
			if strings.HasPrefix(line, "| `"+target+"` |") {
				rows = append(rows, strings.TrimSpace(line))
			}
		}
		if len(rows) != 1 || !strings.Contains(rows[0], "`"+run+"`") || !strings.Contains(rows[0], "`"+staging.SHA+"`") ||
			!strings.Contains(rows[0], label+"(<"+evidence+">)") && !strings.Contains(rows[0], label+"("+evidence+")") ||
			!strings.Contains(rows[0], owner) {
			t.Fatalf("rows for %s = %q, want one flaky row of run %s at %s with its evidence and owner %s", target, rows, run, staging.SHA, owner)
		}
	}
}
