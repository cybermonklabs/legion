package api

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func issueWireSchema(t *testing.T, document []byte, version apiVersion) *jsonschema.Schema {
	t.Helper()
	const location = "https://example.invalid/dispatch-openapi.json"
	spec, err := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, spec); err != nil {
		t.Fatal(err)
	}
	address := fmt.Sprintf("%s#/paths/~1api~1v%d~1issues~1%%7Bkey%%7D/get/responses/200/content/application~1json/schema", location, version)
	schema, err := compiler.Compile(address)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func TestW11IssueWireAgainstOldAndNewSchemas(t *testing.T) {
	r := guardedSpecRig(t)
	path := "/api/v1/issues/" + r.issue.Key
	verification := uploadDocument(t, r.handler, path, "verification.md", "A retained verification document.\n").Artifact.ID
	plan := uploadDocument(t, r.handler, path, "plan.md", "A retained plan document.\n").Artifact.ID
	if verification == "" || plan == "" || verification == plan {
		t.Fatal("expected distinct legacy documents")
	}
	type schemaPair struct{ old, successor *jsonschema.Schema }
	schemas := map[apiVersion]schemaPair{}
	for _, version := range []apiVersion{apiV1, apiV2} {
		name := fmt.Sprintf("old-v%d-schema.json", version)
		raw, err := os.ReadFile(filepath.Join(os.Getenv("RT_INPUTS"), name))
		if err != nil {
			t.Fatal(err)
		}
		schemas[version] = schemaPair{issueWireSchema(t, raw, version), issueWireSchema(t, renderOpenAPI(t, version), version)}
	}
	runClient := func(marked bool) {
		t.Helper()
		binary := os.Getenv("W11_CLIENT_CHECK")
		if binary == "" {
			return
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if q.Method != http.MethodGet || !slices.Contains(strings.Split(q.URL.Query().Get("include"), ","), "requirements_as_nodes") {
				t.Errorf("the new daemon did not request the marker: %s %s", q.Method, q.URL.RequestURI())
				http.Error(w, "the proof needs a negotiated issue read", http.StatusBadRequest)
				return
			}
			q.Header.Set("X-Dispatch-User", "alice")
			r.handler.ServeHTTP(w, q)
		}))
		defer server.Close()
		command := exec.CommandContext(t.Context(), binary, "-test.v", "-test.run=^TestW11DaemonNegotiatedIssue$")
		command.Env = append(os.Environ(), "W11_DISPATCH_URL="+server.URL, "W11_ISSUE_KEY="+r.issue.Key,
			"W11_MARKED="+strconv.FormatBool(marked), "W11_PRIMARY_ID="+r.issue.PrimaryArtifactID, "W11_VERIFICATION_ID="+verification)
		output, err := command.CombinedOutput()
		if err != nil || !strings.Contains(string(output), "--- PASS: TestW11DaemonNegotiatedIssue ") {
			t.Fatalf("the daemon issue read failed with marked=%v: %v\n%s", marked, err, output)
		}
		t.Logf("real daemon verified marked=%v\n%s", marked, output)
	}
	for _, marked := range []bool{false, true} {
		if marked {
			announceSpecWriter(t, r, "capable")
			addSpecWriter(t, r, "capable", true)
			markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
		}
		runClient(marked)
		for _, version := range []apiVersion{apiV1, apiV2} {
			for _, requested := range []bool{false, true} {
				name := fmt.Sprintf("v%d_marked_%t_requested_%t", version, marked, requested)
				t.Run(name, func(t *testing.T) {
					query := ""
					if version == apiV2 {
						query = "?exclude=artifacts&include=children"
						if requested {
							query += ",requirements_as_nodes"
						}
					} else if requested {
						query = "?include=requirements_as_nodes"
					}
					response := r.asAlice(http.MethodGet, fmt.Sprintf("/api/v%d/issues/%s%s", version, r.issue.Key, query), nil)
					requireTaken(t, name, response, http.StatusOK)
					value, err := jsonschema.UnmarshalJSON(response.Body)
					if err != nil {
						t.Fatal(err)
					}
					row := value.(map[string]any)
					flag, present := row["requirements_as_nodes"]
					if present != requested || (requested && flag != marked) {
						t.Errorf("requirements_as_nodes presence=%v value=%v, want presence=%v marked=%v", present, flag, requested, marked)
					}
					if row["plan_artifact_id"] != plan || row["verification_artifact_id"] != verification {
						t.Fatal("legacy issue document IDs changed")
					}
					pair := schemas[version]
					if err := pair.successor.Validate(row); err != nil {
						t.Errorf("successor client rejected the real response: %v", err)
					}
					oldErr := pair.old.Validate(row)
					if version == apiV2 && requested {
						if oldErr == nil || !strings.Contains(oldErr.Error(), "requirements_as_nodes") {
							t.Errorf("old strict client did not reject the opted-in marker: %v", oldErr)
						}
					} else if oldErr != nil {
						t.Errorf("old client rejected the real response: %v", oldErr)
					}
					if requested {
						row["requirements_as_nodes"] = "false"
						if err := pair.successor.Validate(row); err == nil || !strings.Contains(err.Error(), "requirements_as_nodes") {
							t.Errorf("successor schema did not reject a string marker: %v", err)
						}
					}
				})
			}
		}
	}
	bad := r.asAlice(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"?include=requirements_as_nodes,false", nil)
	requireTaken(t, "an invalid v2 include value", bad, http.StatusBadRequest)
}
