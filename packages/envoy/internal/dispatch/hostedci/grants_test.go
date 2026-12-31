package hostedci

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

func exampleGrant() map[string]any {
	return map[string]any{
		"name":                "envoy",
		"principal":           "principalSet://iam.googleapis.com/projects/123456/locations/global/workloadIdentityPools/example-pool/attribute.main_job_workflow/example-org/example-repo/.github/workflows/envoy.yaml@refs/heads/main.",
		"repository_owner_id": "1000001",
		"repository_id":       "2000001",
		"ref":                 "refs/heads/main",
		"job_workflow_ref":    "example-org/example-repo/.github/workflows/envoy.yaml@refs/heads/main",
		"environment":         "",
		"events":              []any{"push", "schedule", "workflow_dispatch"},
		"read":                []any{"example-org/example-repo"},
		"census":              []any{map[string]any{"repository": "example-org/example-repo", "workflow": ".github/workflows/envoy.yaml"}},
	}
}

func grantsJSON(t *testing.T, grants ...map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(grants)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestParseGrantsReadsTheDocumentedGrant(t *testing.T) {
	t.Parallel()
	grants, err := ParseGrants(grantsJSON(t, exampleGrant()))
	if err != nil {
		t.Fatal(err)
	}
	want := Grant{
		Name:              "envoy",
		Principal:         exampleGrant()["principal"].(string),
		RepositoryOwnerID: "1000001",
		RepositoryID:      "2000001",
		Ref:               "refs/heads/main",
		JobWorkflowRef:    "example-org/example-repo/.github/workflows/envoy.yaml@refs/heads/main",
		Events:            []string{"push", "schedule", "workflow_dispatch"},
		Read:              []string{"example-org/example-repo"},
		Census:            []CensusScope{{Repository: "example-org/example-repo", Workflow: ".github/workflows/envoy.yaml"}},
	}
	if len(grants) != 1 || !grantsEqual(grants[0], want) {
		t.Fatalf("ParseGrants = %+v, want %+v", grants, want)
	}
	if !grants[0].ReadsRepository("example-org/example-repo") || grants[0].ReadsRepository("example-org/other-repo") {
		t.Error("ReadsRepository answers other than the read list")
	}
	if !grants[0].CountsScope("example-org/example-repo", ".github/workflows/envoy.yaml") || grants[0].CountsScope("example-org/example-repo", ".github/workflows/other.yaml") {
		t.Error("CountsScope answers other than the census list")
	}
}

func grantsEqual(a, b Grant) bool {
	return a.Name == b.Name && a.Principal == b.Principal && a.RepositoryOwnerID == b.RepositoryOwnerID &&
		a.RepositoryID == b.RepositoryID && a.Ref == b.Ref && a.JobWorkflowRef == b.JobWorkflowRef &&
		a.Environment == b.Environment && slices.Equal(a.Events, b.Events) && slices.Equal(a.Read, b.Read) &&
		slices.Equal(a.Census, b.Census)
}

func TestParseGrantsReadsAnEmptyValueAsNoGrant(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "  \n"} {
		grants, err := ParseGrants(raw)
		if err != nil || grants != nil {
			t.Errorf("ParseGrants(%q) = %v, %v, want no grant and no error", raw, grants, err)
		}
	}
}

func TestParseGrantsRefusesEachMalformedGrant(t *testing.T) {
	t.Parallel()
	with := func(change func(grant map[string]any)) string {
		grant := maps.Clone(exampleGrant())
		change(grant)
		return grantsJSON(t, grant)
	}
	for _, row := range []struct {
		name, raw string
	}{
		{"malformed JSON", `[{"name": "envoy"`},
		{"an object, not an array", `{"name": "envoy"}`},
		{"an empty array", `[]`},
		{"text after the array", grantsJSON(t, exampleGrant()) + ` []`},
		{"an unknown member", with(func(g map[string]any) { g["repositories"] = []any{"example-org/example-repo"} })},
		{"an empty name", with(func(g map[string]any) { g["name"] = "" })},
		{"an empty repository_owner_id", with(func(g map[string]any) { g["repository_owner_id"] = "" })},
		{"an empty repository_id", with(func(g map[string]any) { g["repository_id"] = "" })},
		{"an empty ref", with(func(g map[string]any) { g["ref"] = "" })},
		{"an empty job_workflow_ref", with(func(g map[string]any) { g["job_workflow_ref"] = "" })},
		{"no events", with(func(g map[string]any) { g["events"] = []any{} })},
		{"an empty event", with(func(g map[string]any) { g["events"] = []any{"push", ""} })},
		{"an owner id that is not a number", with(func(g map[string]any) { g["repository_owner_id"] = "example-org" })},
		{"a repository id that is not a number", with(func(g map[string]any) { g["repository_id"] = "example-repo" })},
		{"a short ref", with(func(g map[string]any) { g["ref"] = "main" })},
		{"a job_workflow_ref of another ref", with(func(g map[string]any) {
			g["job_workflow_ref"] = "example-org/example-repo/.github/workflows/envoy.yaml@refs/heads/release"
		})},
		{"a job_workflow_ref with no ref", with(func(g map[string]any) {
			g["job_workflow_ref"] = "example-org/example-repo/.github/workflows/envoy.yaml"
		})},
		{"the pull_request event", with(func(g map[string]any) { g["events"] = []any{"push", "pull_request"} })},
		{"the pull_request_target event", with(func(g map[string]any) { g["events"] = []any{"pull_request_target"} })},
		{"the merge_group event", with(func(g map[string]any) { g["events"] = []any{"merge_group"} })},
		{"the workflow_run event", with(func(g map[string]any) { g["events"] = []any{"push", "workflow_run"} })},
		{"the repository_dispatch event", with(func(g map[string]any) { g["events"] = []any{"repository_dispatch"} })},
		{"an event GitHub does not send", with(func(g map[string]any) { g["events"] = []any{"schedule", "Push"} })},
		{"neither read nor census", with(func(g map[string]any) { delete(g, "read"); delete(g, "census") })},
		{"an upper-case read repository", with(func(g map[string]any) { g["read"] = []any{"Example-Org/example-repo"} })},
		{"a read repository with no owner", with(func(g map[string]any) { g["read"] = []any{"example-repo"} })},
		{"a read repository whose name begins with a dot", with(func(g map[string]any) { g["read"] = []any{"example-org/.example-repo"} })},
		{"a census repository whose name begins with a hyphen", with(func(g map[string]any) {
			g["census"] = []any{map[string]any{"repository": "example-org/-example-repo", "workflow": ".github/workflows/envoy.yaml"}}
		})},
		{"an upper-case census repository", with(func(g map[string]any) {
			g["census"] = []any{map[string]any{"repository": "Example-Org/example-repo", "workflow": ".github/workflows/envoy.yaml"}}
		})},
		{"a census workflow outside .github/workflows", with(func(g map[string]any) {
			g["census"] = []any{map[string]any{"repository": "example-org/example-repo", "workflow": "envoy.yaml"}}
		})},
		{"a census workflow in a subdirectory", with(func(g map[string]any) {
			g["census"] = []any{map[string]any{"repository": "example-org/example-repo", "workflow": ".github/workflows/nested/envoy.yaml"}}
		})},
		{"a name used twice", grantsJSON(t, exampleGrant(), exampleGrant())},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			grants, err := ParseGrants(row.raw)
			if err == nil {
				t.Fatalf("ParseGrants admitted %+v", grants)
			}
		})
	}
}

func TestParseGrantsNamesNoValueOfTheSetting(t *testing.T) {
	t.Parallel()
	const secretish = "refs-heads-example-value-0123"
	badRef := maps.Clone(exampleGrant())
	badRef["ref"] = secretish
	badRef["job_workflow_ref"] = "example-org/example-repo/.github/workflows/envoy.yaml@" + secretish
	unknownMember := maps.Clone(exampleGrant())
	unknownMember[secretish] = true
	for name, raw := range map[string]string{
		"a ref that is not a full ref": grantsJSON(t, badRef),
		"a member no grant has":        grantsJSON(t, unknownMember),
		"malformed JSON":               `[{"name": "` + secretish + `" ` + secretish + `}]`,
	} {
		_, err := ParseGrants(raw)
		if err == nil {
			t.Fatalf("ParseGrants admitted %s", name)
		}
		if strings.Contains(err.Error(), secretish) {
			t.Errorf("the refusal of %s, %q, names the setting's value", name, err)
		}
	}
}

func TestEnrolledIsEveryRepositoryAGrantReads(t *testing.T) {
	t.Parallel()
	first := exampleGrant()
	first["read"] = []any{"example-org/example-repo", "example-org/example-sessions"}
	second := maps.Clone(exampleGrant())
	second["name"] = "census-only"
	delete(second, "read")
	second["census"] = []any{map[string]any{"repository": "example-org/example-runbook", "workflow": ".github/workflows/runbook.yaml"}}
	grants, err := ParseGrants(grantsJSON(t, first, second))
	if err != nil {
		t.Fatal(err)
	}
	got := slices.Sorted(maps.Keys(Enrolled(grants)))
	want := []string{"example-org/example-repo", "example-org/example-sessions"}
	if !slices.Equal(got, want) {
		t.Errorf("Enrolled = %v, want %v", got, want)
	}
}

func TestAudienceRefusalRefusesAGoogleWorkloadIdentityAudience(t *testing.T) {
	t.Parallel()
	for _, audience := range []string{
		"//iam.googleapis.com/projects/123456/locations/global/workloadIdentityPools/example-pool/providers/example-provider",
		"https://iam.googleapis.com/projects/123456/locations/global/workloadIdentityPools/example-pool/providers/example-provider",
		"https://sts.googleapis.com",
		"HTTPS://IAM.GOOGLEAPIS.COM/projects/123456",
	} {
		if AudienceRefusal(audience) == nil {
			t.Errorf("AudienceRefusal(%q) admitted it", audience)
		}
	}
	for _, audience := range []string{"https://dispatch.example.test/hosted-ci", "dispatch-hosted-ci"} {
		if err := AudienceRefusal(audience); err != nil {
			t.Errorf("AudienceRefusal(%q) = %v, want none", audience, err)
		}
	}
}

func TestSettingsAreConfiguredOnlyWithAllThree(t *testing.T) {
	t.Parallel()
	grants := []Grant{{Name: "envoy"}}
	for _, row := range []struct {
		settings Settings
		want     bool
	}{
		{Settings{Issuer: "https://token.actions.githubusercontent.com", Audience: "dispatch", Grants: grants}, true},
		{Settings{Audience: "dispatch", Grants: grants}, false},
		{Settings{Issuer: "https://token.actions.githubusercontent.com", Grants: grants}, false},
		{Settings{Issuer: "https://token.actions.githubusercontent.com", Audience: "dispatch"}, false},
		{Settings{}, false},
	} {
		if got := row.settings.Configured(); got != row.want {
			t.Errorf("%+v.Configured() = %v, want %v", row.settings, got, row.want)
		}
	}
}
