//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func loneCRForms(value string) []string {
	middle := len(value) / 2
	return []string{value[:middle] + "\r" + value[middle:], "\r" + value, value + "\r"}
}

func lineEndingForms(value string) []string {
	middle := len(value) / 2
	return []string{value[:middle] + "\n" + value[middle:], value[:middle] + "\r\n" + value[middle:]}
}

func identifierForms(value string) []string {
	return append(append(loneCRForms(value), value), lineEndingForms(value)...)
}

// Labels keep their trim and case-folded keys. URLs keep their stored bytes, but the existing URL
// parser still refuses an interior CR. A fix_check keeps its exact bytes and set-once rule.
func TestIssueIdentifierWritesWarnOfALoneCR(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("CI%c%c", 'A'+projects/26, 'A'+projects%26), "An issue's identifiers", "A spec\n").Key
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			t.Run("create labels", func(t *testing.T) {
				project := strings.Split(issue(t), "-")[0]
				for index, sent := range identifierForms("Plain label") {
					response := apitest.DispatchRequest(t, handler, http.MethodPost, prefix+"/issues", map[string]any{
						"project": project, "title": fmt.Sprintf("Labelled %d", index), "force": true, "labels": []string{sent},
					}, "alice")
					key := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create a labelled issue", response, http.StatusCreated)).Key
					if got := apitest.IssueLabels(t, database, key); !slices.Equal(got, []string{strings.TrimSpace(sent)}) {
						t.Errorf("labels = %q, want the existing trim of %q", got, sent)
					}
					if n := apitest.IssueEventCount(t, database, key, "issue.created"); n != 1 {
						t.Errorf("created events = %d, want 1", n)
					}
				}
			})
			for _, field := range []string{"labels", "labels_add"} {
				t.Run(field, func(t *testing.T) {
					key := issue(t)
					var expected []string
					for _, sent := range identifierForms("Plain label") {
						response := apitest.DispatchRequest(t, handler, http.MethodPatch, prefix+"/issues/"+key, map[string]any{field: []string{sent}}, "alice")
						apitest.WantStatus(t, field, response, http.StatusOK)
						trimmed := strings.TrimSpace(sent)
						if field == "labels" {
							expected = []string{trimmed}
						} else if !slices.Contains(expected, trimmed) {
							expected = append(expected, trimmed)
						}
						if got := apitest.IssueLabels(t, database, key); !slices.Equal(got, expected) {
							t.Errorf("labels = %q, want %q", got, expected)
						}
						var eventLabels []string
						event := apitest.StoredText(t, database, "the label event", `select payload->'labels' from events where issue_key = $1 and type = 'issue.updated' order by id desc limit 1`, key)
						if err := json.Unmarshal([]byte(event), &eventLabels); err != nil || !slices.Equal(eventLabels, expected) {
							t.Fatalf("event labels = %q (%v), want %q", eventLabels, err, expected)
						}
					}
				})
			}
			t.Run("label filter", func(t *testing.T) {
				key := issue(t)
				for _, sent := range identifierForms("Plain label") {
					apitest.SeedExec(t, database, "the label to find", `update issues set labels = array[$2::text] where key = $1`, key, strings.TrimSpace(sent))
					path := prefix + "/issues?" + url.Values{"project": {strings.Split(key, "-")[0]}, "label": {sent}}.Encode()
					before := apitest.EventCount(t, database, key)
					response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
					apitest.WantStatus(t, "list by label", response, http.StatusOK)
					var rows []displaymodel.IssueSummary
					if prefix == "/api/v1" {
						rows = apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
					} else {
						rows = apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response).Items
					}
					if len(rows) != 1 || rows[0].Key != key || !slices.Equal(apitest.IssueLabels(t, database, key), []string{strings.TrimSpace(sent)}) {
						t.Fatalf("label filter %q returned %+v or changed its stored label", sent, rows)
					}
					if apitest.EventCount(t, database, key) != before {
						t.Fatal("a label read appended an event")
					}
				}
			})
			t.Run("external_links.url", func(t *testing.T) {
				key := issue(t)
				address := "https://example.com/tracker/" + key
				for _, sent := range append(loneCRForms(address), address, address+"/lf\n", address+"/crlf\r\n") {
					before := apitest.StoredText(t, database, "the links", `select coalesce(string_agg(url, '|'), '') from issue_external_links where issue_key = $1`, key)
					events := apitest.EventCount(t, database, key)
					response := apitest.DispatchRequest(t, handler, http.MethodPatch, prefix+"/issues/"+key, map[string]any{"external_links": []map[string]string{{"url": sent}}}, "alice")
					want := sent
					if _, err := url.ParseRequestURI(strings.TrimSpace(sent)); err != nil {
						apitest.ExpectRefusal(t, "the existing URL parser", response, http.StatusBadRequest, "INVALID_URL")
						want = before
						if apitest.EventCount(t, database, key) != events {
							t.Fatal("an invalid URL appended an event")
						}
					} else {
						apitest.WantStatus(t, "the link", response, http.StatusOK)
					}
					if got := apitest.StoredText(t, database, "the links", `select coalesce(string_agg(url, '|'), '') from issue_external_links where issue_key = $1`, key); got != want {
						t.Errorf("link = %q, want %q", got, want)
					}
				}
			})
			t.Run("fix_check", func(t *testing.T) {
				project := strings.Split(issue(t), "-")[0]
				daemon := apitest.DaemonSessionOf(project)
				titles := []string{"Gamma ledger rotation", "Orbit cache warmup", "Vector parser alignment", "Nimbus packet routing", "Quartz index pruning", "Harbor socket binding"}
				for index, sent := range identifierForms("k-ci") {
					key := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create a fix issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": titles[index], "force": true}, "alice"), http.StatusCreated)).Key
					id := uuid.NewString()
					apitest.PutStepOK(t, handler, key, id, apitest.ImplementerStart(daemon))
					response := apitest.PutCommits(t, handler, prefix, key, id, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"fix_check": sent}))
					record := apitest.DecodeBody[model.StepRecord](t, apitest.WantStatus(t, "the fix check", response, http.StatusOK))
					if apitest.PtrText(record.FixCheck) != sent || apitest.StoredText(t, database, "the fix check", `select attributes->>'fix_check' from workflow_nodes where id = $1`, id) != sent {
						t.Errorf("fix_check did not keep %q as sent", sent)
					}
					before := apitest.CountRows(t, database, `select count(*) from workflow_tuples where from_id = $1`, id)
					apitest.WantStatus(t, "a later fix check", apitest.PutCommits(t, handler, prefix, key, id, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"fix_check": "another-check"})), http.StatusOK)
					if got := apitest.StoredText(t, database, "the first fix check", `select attributes->>'fix_check' from workflow_nodes where id = $1`, id); got != sent || apitest.CountRows(t, database, `select count(*) from workflow_tuples where from_id = $1`, id) != before {
						t.Fatal("a later check changed the set-once check or appended a tuple")
					}
				}
			})
		})
	}
}

func warningLine(logged, marker string) string {
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, marker) {
			return line
		}
	}
	return ""
}

func requireIdentifierWarning(t *testing.T, logged *apitest.LogBuffer, route, field string, want bool) {
	t.Helper()
	line := warningLine(logged.String(), "identifier holds a lone carriage return")
	if got := line != ""; got != want {
		t.Fatalf("identifier warning present = %t, want %t; logs:\n%s", got, want, logged.String())
	}
	if want && (!strings.Contains(line, "level=WARN") || !strings.Contains(line, "route="+fmt.Sprintf("%q", route)) ||
		!strings.Contains(line, "field="+field)) {
		t.Errorf("identifier warning = %s, want WARN for %s field %s", line, route, field)
	}
}

//nolint:paralleltest // captureLog replaces the default logger.
func TestIssueCreateWarnsOfLabelsOnlyWhenTheirValidationIsReached(t *testing.T) {
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateInteractionIssue(t, handler, "WARN", "Warning order", "A spec\n")
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			for _, row := range []struct {
				name   string
				fields map[string]any
				code   string
				warn   bool
			}{
				{"too many blockers", map[string]any{"blocked_by": strings.Fields(strings.Repeat("WARN-1 ", 21))}, "BLOCKED_BY_INPUT", false},
				{"invalid project", map[string]any{"project": "not/a/project"}, "INVALID_ISSUE", false},
				{"missing title", map[string]any{"title": ""}, "INVALID_ISSUE", false},
				{"long title", map[string]any{"title": strings.Repeat("x", 1001)}, "CAP_EXCEEDED", false},
				{"invalid label", map[string]any{"labels": []string{"plain\rlabel", " "}}, "LABELS_INPUT", true},
				{"invalid priority", map[string]any{"priority": "later"}, "INVALID_PRIORITY", true},
			} {
				t.Run(row.name, func(t *testing.T) {
					fields := map[string]any{
						"project": "WARN", "title": "Refused create", "force": true, "labels": []string{"plain\rlabel"},
					}
					for name, value := range row.fields {
						fields[name] = value
					}
					logged := apitest.CaptureLog(t)
					request := apitest.NewDispatchRequest(t, http.MethodPost, prefix+"/issues", fields, "alice")
					request.Header.Set("User-Agent", t.Name())
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					apitest.ExpectRefusal(t, row.name, response, http.StatusBadRequest, row.code)
					requireIdentifierWarning(t, logged, http.MethodPost+" "+prefix+"/issues", "labels", row.warn)
				})
			}
		})
	}
}

//nolint:paralleltest // captureLog replaces the default logger.
func TestDesignGateWarningsFollowEachValidatedEntry(t *testing.T) {
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "WARN", "Design-gate warning order", "A spec\n").Key
	for _, route := range []struct{ name, method, path, pattern, member string }{
		{"v1", http.MethodPut, "/api/v1/issues/" + issue + "/design-gates", "/api/v1/issues/{key}/design-gates", "gates"},
		{"v2", http.MethodPatch, "/api/v2/issues/" + issue, "/api/v2/issues/{key}", "design_gates"},
	} {
		t.Run(route.name, func(t *testing.T) {
			for _, row := range []struct {
				name  string
				gates []issues.IssueDesignGateInputForTest
				warn  bool
			}{
				{"later invalid step", []issues.IssueDesignGateInputForTest{
					{Step: "criteria", ArtifactID: "criterion\rdoc"}, {Step: "not-a-step", ArtifactID: "plain"},
				}, true},
				{"later duplicate step", []issues.IssueDesignGateInputForTest{
					{Step: "criteria", ArtifactID: "criterion\rdoc"}, {Step: "criteria", ArtifactID: "plain"},
				}, true},
				{"later missing document", []issues.IssueDesignGateInputForTest{
					{Step: "criteria", ArtifactID: "criterion\rdoc"}, {Step: "spec"},
				}, true},
				{"invalid step before warning", []issues.IssueDesignGateInputForTest{
					{Step: "not-a-step", ArtifactID: "criterion\rdoc"}, {Step: "spec", ArtifactID: "spec\rdoc"},
				}, false},
				{"duplicate step before warning", []issues.IssueDesignGateInputForTest{
					{Step: "criteria", ArtifactID: "plain"}, {Step: "criteria", ArtifactID: "criterion\rdoc"},
				}, false},
			} {
				t.Run(row.name, func(t *testing.T) {
					before := apitest.EventCount(t, database, issue)
					logged := apitest.CaptureLog(t)
					request := apitest.NewDispatchRequest(t, route.method, route.path, map[string]any{route.member: row.gates}, "alice")
					request.Header.Set("User-Agent", t.Name())
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					apitest.ExpectRefusal(t, row.name, response, http.StatusBadRequest, "INVALID_ISSUE")
					requireIdentifierWarning(t, logged, route.method+" "+route.pattern, "artifact_id", row.warn)
					if got := apitest.CountRows(t, database, `select count(*) from design_gates where issue = $1`, issue); got != 0 {
						t.Errorf("refused publication stored %d gates, want none", got)
					}
					if apitest.EventCount(t, database, issue) != before {
						t.Error("refused publication appended an issue event")
					}
				})
			}
		})
	}
}

func TestDocumentAndDeliveryIdentifierWritesWarnOfALoneCR(t *testing.T) {
	t.Parallel()
	live := true
	sends := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sends)
	testcleanup.Add(t, listener.Close)
	options := testserver.ArchitectureAppOptions(t, apitest.DeliverySettingsGitHub())
	options.EnvoyURL, options.Files, options.Relay = listener.URL, filestest.NewMemory(), true
	handler, database, _ := testserver.NewTestServer(t, options)
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("CM%c%c", 'A'+projects/26, 'A'+projects%26), "A document's identifiers", "A spec\n").Key
	}
	stored := func(t *testing.T, what, query string, args ...any) string {
		t.Helper()
		return apitest.StoredText(t, database, what, query, args...)
	}
	idOf := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			for _, target := range []string{"issues", "projects", "agents"} {
				for _, multipart := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s multipart=%t", target, multipart), func(t *testing.T) {
						for _, sent := range identifierForms("Plain notes") {
							key := ""
							if target != "agents" {
								key = issue(t)
							}
							column, owner := "issue_key", key
							if target == "projects" {
								column, owner = "project_key", strings.Split(key, "-")[0]
							}
							if target == "agents" {
								column, owner = "session_id", uuid.NewString()
							}
							path := prefix + "/" + target + "/" + owner + "/artifacts"
							var response *httptest.ResponseRecorder
							if !multipart {
								response = apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{"name": sent, "content": "# Notes\n"}, "alice")
							} else {
								file, media, content := "notes.md", "text/markdown", []byte("# Notes\n")
								if target == "agents" {
									file, media, content = "notes.bin", "application/octet-stream", []byte("payload")
								}
								response = apitest.MultipartRequest(t, handler, path, map[string]string{"name": sent}, file, media, content, "alice")
							}
							if target == "agents" && !multipart {
								apitest.ExpectRefusal(t, "an agent's JSON document", response, http.StatusBadRequest, "ARTIFACT_INPUT")
								if apitest.CountRows(t, database, `select count(*) from artifacts where session_id = $1`, owner) != 0 {
									t.Fatal("a JSON document reached the agent conversation")
								}
								continue
							}
							apitest.WantStatus(t, "the upload", response, http.StatusCreated)
							if apitest.CountRows(t, database, `select count(*) from artifacts where `+column+` = $1 and name = $2`, owner, strings.TrimSpace(sent)) != 1 {
								t.Fatalf("the upload did not store the trimmed name %q", sent)
							}
						}
					})
				}
			}
			t.Run("rename", func(t *testing.T) {
				document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue(t), "plain.md", "# Plain\n").Artifact
				for index, sent := range identifierForms("Plain title") {
					response := apitest.DispatchRequest(t, handler, http.MethodPatch, prefix+"/artifacts/"+document.ID, map[string]any{"name": sent}, "alice")
					apitest.WantStatus(t, "rename", response, http.StatusOK)
					if got := stored(t, "the name", `select name from artifacts where id = $1::uuid`, document.ID); got != strings.TrimSpace(sent) {
						t.Errorf("name = %q, want trim of %q", got, sent)
					}
					if n := apitest.CountRows(t, database, `select count(*) from events where type = 'artifact.renamed' and payload->'artifact'->>'id' = $1`, document.ID); n != int64(index+1) {
						t.Errorf("rename events = %d, want %d", n, index+1)
					}
				}
			})
			for _, field := range []string{"url", "config_fingerprint"} {
				t.Run("deploy "+field, func(t *testing.T) {
					for _, sent := range identifierForms("external-resource") {
						program := "lone-cr-" + uuid.NewString()
						body := map[string]any{"repo": "acme/lone-cr", "program": program, "commit": apitest.AfterMergeC1, "url": "https://deploys.example/run", "config_fingerprint": "configuration"}
						body[field] = sent
						response := apitest.DispatchRequest(t, handler, http.MethodPost, prefix+"/deploys", body, "alice")
						apitest.WantStatus(t, "record deploy", response, http.StatusCreated)
						if got := stored(t, field, `select `+field+` from deploys where repo = 'acme/lone-cr' and program = $1`, program); got != sent {
							t.Errorf("%s = %q, want %q", field, got, sent)
						}
					}
				})
			}
			texts := map[string]string{"deploy_workflow_path": ".github/workflows/deploy.yml", "pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "production_apply_step_name": "apply step", "staging_e2e_job_name": "e2e job", "staging_apply_job_name": "staging apply", "pr_checks_rollup_job_name": "rollup job"}
			lists := map[string]string{"production_job_names": "release job", "population_authors": "author", "excluded_repos": "acme/old"}
			for _, values := range []map[string]string{texts, lists} {
				for field, value := range values {
					t.Run("settings "+field, func(t *testing.T) {
						for _, sent := range identifierForms(value) {
							body := map[string]any{"deploy_repo": "acme/widgets"}
							for key, text := range texts {
								body[key] = text
							}
							for key, text := range lists {
								body[key] = []string{text}
							}
							if _, list := lists[field]; list {
								body[field] = []string{sent}
							} else {
								body[field] = sent
							}
							response := apitest.DispatchRequest(t, handler, http.MethodPut, prefix+"/settings/delivery", body, "alice")
							if strings.HasSuffix(field, "_workflow_path") && sent != value {
								apitest.WantStatus(t, "delivery settings with an unknown workflow", response, http.StatusBadRequest)
								continue
							}
							apitest.WantStatus(t, "delivery settings", response, http.StatusOK)
							want := sent
							if field == "production_job_names" || strings.HasSuffix(field, "_name") {
								want = strings.TrimSpace(sent)
							}
							if got := stored(t, field, `select array_to_string(array[`+field+`]::text[], '|') from delivery_settings`); got != want {
								t.Errorf("%s = %q, want %q", field, got, want)
							}
						}
					})
				}
			}
			t.Run("broadcast session_ids", func(t *testing.T) {
				for index, sent := range identifierForms("gone-session") {
					key := uuid.NewString()
					before := apitest.CountRows(t, database, `select count(*) from broadcasts`)
					response := apitest.KeyedRequest(t, handler, http.MethodPost, prefix+"/broadcasts", map[string]any{"body": fmt.Sprintf("Ship it, %d.", index), "delivery": "btw", "session_ids": []string{"s1", sent}}, "alice", key)
					if _, err := model.ParseRoute("session:" + strings.TrimSpace(sent)); err != nil {
						apitest.ExpectRefusal(t, "the session route grammar", response, http.StatusBadRequest, "BROADCAST_INPUT")
						if apitest.CountRows(t, database, `select count(*) from broadcasts`) != before {
							t.Fatal("a refused broadcast was stored")
						}
						continue
					}
					id := idOf(t, apitest.WantStatus(t, "broadcast", response, http.StatusCreated))
					testserver.AwaitBroadcastDeliveries(t, handler, id)
					if got := stored(t, "the recovery point", `select recovery->'excluded'->0->>'session_id' from request_keys where idempotency_key = $1`, key); got != strings.TrimSpace(sent) {
						t.Errorf("excluded session = %q, want trim of %q", got, sent)
					}
					if apitest.CountRows(t, database, `select count(*) from broadcasts where id = $1::uuid`, id) != 1 {
						t.Fatal("the broadcast was not stored")
					}
				}
			})
		})
	}
	for _, field := range []string{"dismissed", "pinned_items"} {
		t.Run(field, func(t *testing.T) {
			key := issue(t)
			method, path := http.MethodPut, "/api/v1/me/issues/"+key+"/state"
			if field == "pinned_items" {
				method, path = http.MethodPatch, "/api/v2/me/marks/issue/"+key
			}
			for _, sent := range identifierForms("item-marker") {
				response := apitest.DispatchRequest(t, handler, method, path, map[string]any{field: []string{sent}}, "alice")
				apitest.WantStatus(t, "write marker", response, http.StatusOK)
				if got := stored(t, "the marker", `select dismissed->>0 from user_issue_state where issue_key = $1`, key); got != sent {
					t.Errorf("marker = %q, want %q", got, sent)
				}
				if got := stored(t, "the event marker", `select payload->'state'->'dismissed'->>0 from events where type = 'user_state.updated' and project_key = $1 order by id desc limit 1`, strings.Split(key, "-")[0]); got != sent {
					t.Errorf("event marker = %q, want %q", got, sent)
				}
			}
		})
	}
}
