//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const (
	limitedRepo      = "acme/widgets"
	limitedUnseenRun = "bash unseen-project-run.sh"
	limitedSeenRun   = "bash seen-project-run.sh"
)

func namesOfUnseen(t *testing.T, body string) []string {
	t.Helper()
	var answer any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode %.300s: %v", body, err)
	}
	var found []string
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for name, member := range value {
				if strings.Contains(name, apitest.PrivateTestProject+"-") {
					found = append(found, path+".<key>")
				}
				walk(path+"."+name, member)
			}
		case []any:
			for _, member := range value {
				walk(path+"[]", member)
			}
		case string:
			if strings.Contains(value, apitest.PrivateTestProject+"-") || strings.Contains(value, "of the unseen project") || strings.Contains(value, limitedUnseenRun) {
				found = append(found, path)
			}
		}
	}
	walk("", answer)
	slices.Sort(found)
	return slices.Compact(found)
}

func TestALimitedMemberWhileNoProjectIsPrivate(t *testing.T) {
	t.Parallel()
	ranges := apitest.NewCarryRanges(t)
	ranges.Allow(limitedRepo, apitest.FormerA, apitest.FormerB)
	options, github := testserver.AfterMergeGitHubOptions(t, nil, ranges)
	options.TestHooks = true
	rig := testserver.NewPrivateProjectRig(t, options)
	const seen, unseen, limited, full = apitest.BrokerTestProject, apitest.PrivateTestProject, apitest.AccessRestricted, "alice"
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", seen)
	if private := apitest.CountRows(t, rig.Database, `select count(*) from projects where visibility = 'private'`); private != 0 {
		t.Fatalf("%d projects are private, want none", private)
	}

	blocker := rig.Issue(t, unseen, "A blocker of the unseen project", nil)
	above := rig.Issue(t, unseen, "A parent of the unseen project", map[string]any{"priority": 1})
	seenBlocker := rig.Issue(t, seen, "A blocker that is seen", nil)
	otherBlocker := rig.Issue(t, seen, "Another blocker that is seen", nil)
	newWork := func(title string) string {
		return rig.Issue(t, seen, title, map[string]any{"parent": above, "blocked_by": []string{blocker, seenBlocker}})
	}
	work := newWork("The work")
	child := rig.Issue(t, unseen, "A child of the unseen project", map[string]any{"parent": work})
	seenChild := rig.Issue(t, seen, "A child that is seen", map[string]any{"parent": work, "blocked_by": []string{blocker}})

	send := func(t *testing.T, login, method, path string, body any, status int) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, rig.Handler, method, path, body, login)
		if answer.Code != status {
			t.Fatalf("%s %s as %s: %d %.900s, want %d", method, path, login, answer.Code, answer.Body, status)
		}
		return answer.Body.String()
	}
	requireRead := func(t *testing.T, path string) {
		t.Helper()
		if len(namesOfUnseen(t, send(t, full, http.MethodGet, path, nil, http.StatusOK))) == 0 {
			t.Fatalf("GET %s names the unseen project nowhere to a full member", path)
		}
		body := send(t, limited, http.MethodGet, path, nil, http.StatusOK)
		if named := namesOfUnseen(t, body); len(named) != 0 {
			t.Errorf("GET %s names the unseen project to a limited member in %v", path, named)
		}
	}
	links := func(t *testing.T, key string) string {
		t.Helper()
		var held string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(i.parent_key, 'none') || ' | ' ||
			coalesce((select string_agg(l.target_key, ',' order by l.target_key) from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by'), '')
			from issues i where i.key = $1`, key).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}

	t.Run("read v1", func(t *testing.T) { requireRead(t, "/api/v1/issues/"+work) })
	t.Run("read v2 with children", func(t *testing.T) { requireRead(t, "/api/v2/issues/"+work+"?include=children,blocks") })
	t.Run("map v1", func(t *testing.T) { requireRead(t, "/api/v1/issues/"+work+"/map") })
	t.Run("map v2", func(t *testing.T) { requireRead(t, "/api/v2/issues/"+work+"/map") })
	t.Run("the seen child stays in the read and the map", func(t *testing.T) {
		for _, path := range []string{"/api/v1/issues/" + work, "/api/v1/issues/" + work + "/map"} {
			if body := send(t, limited, http.MethodGet, path, nil, http.StatusOK); !strings.Contains(body, seenChild) {
				t.Errorf("GET %s leaves out %s: %.900s", path, seenChild, body)
			}
		}
	})
	t.Run("list v1 is refused", func(t *testing.T) {
		if body := send(t, limited, http.MethodGet, "/api/v1/issues?project="+seen, nil, http.StatusForbidden); !strings.Contains(body, "RESTRICTED_MEMBER") {
			t.Errorf("the refusal: %s", body)
		}
	})
	t.Run("list v2", func(t *testing.T) { requireRead(t, "/api/v2/issues?project="+seen) })

	for _, version := range []string{"v1", "v2"} {
		for _, write := range []struct {
			name string
			body map[string]any
			want func() string
		}{
			{"a title", map[string]any{"title": "Another title"}, func() string { return above + " | " + seenBlocker + "," + blocker }},
			{"needs []", map[string]any{"needs": []string{}}, func() string { return above + " | " + blocker }},
			{"blocked_by []", map[string]any{"blocked_by": []string{}}, func() string { return above + " | " + blocker }},
			{"needs of another seen issue", map[string]any{"needs": []string{otherBlocker}}, func() string { return above + " | " + otherBlocker + "," + blocker }},
			{"parent null", map[string]any{"parent": nil}, func() string { return above + " | " + seenBlocker + "," + blocker }},
		} {
			t.Run(version+" "+write.name, func(t *testing.T) {
				key := newWork(fmt.Sprintf("%s for %s", write.name, version))
				body := send(t, limited, http.MethodPatch, "/api/"+version+"/issues/"+key, write.body, http.StatusOK)
				if named := namesOfUnseen(t, body); len(named) != 0 {
					t.Errorf("the answer names the unseen project in %v", named)
				}
				if got := links(t, key); got != write.want() {
					t.Errorf("stored parent | blockers: %s, want %s", got, write.want())
				}
			})
		}
	}

	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+work, "verification.md",
		apitest.CheckStatesBlock("both", "", "Both issues run this one.")+apitest.CheckStatesBlock("unseen", "", "The child alone runs this one."))
	apitest.WriteHeadOf(t, rig.Database, limitedRepo, 7, work, apitest.PrEventOf("opened", apitest.FormerA, 0))
	testserver.SetDefaultRepository(t, rig.Handler, seen, limitedRepo)
	github.Carry("main", apitest.FormerA)
	record := func(issue, check, run string) string {
		return apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, full, apitest.ResultBody(
			"dispatch://"+work+"/artifact/verification-md#b-"+check, "pass", apitest.FormerA, map[string]any{"run": run, "run_branch": "main", "surface": "cli"})).ID
	}
	earlier := record(child, "both", limitedUnseenRun)
	record(child, "unseen", limitedUnseenRun)
	later := record(work, "both", limitedSeenRun)

	past := "?as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	for _, path := range []string{"/api/v1/issues/" + work + "/results", "/api/v2/issues/" + work + "/checks",
		"/api/v1/issues/" + work + "/results" + past, "/api/v2/issues/" + work + "/checks" + past} {
		t.Run("results "+path, func(t *testing.T) {
			requireRead(t, path)
			body := send(t, limited, http.MethodGet, path, nil, http.StatusOK)
			if strings.Contains(body, earlier) || !strings.Contains(body, later) {
				t.Errorf("GET %s holds the unseen result: %t, the seen one: %t, want false and true", path, strings.Contains(body, earlier), strings.Contains(body, later))
			}
		})
	}
	t.Run("supersession of an unseen result", func(t *testing.T) {
		path := "/api/v2/results/" + later + "/supersession"
		body := func(id string) map[string]any {
			return apitest.SupersessionBody(id, "The second run repeats the check on a repaired gateway.")
		}
		missing := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, path, body(uuid.NewString()), limited)
		of := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, path, body(earlier), limited)
		if missing.Code < 400 || of.Code != missing.Code || of.Body.String() != missing.Body.String() {
			t.Errorf("naming the unseen result: %d %.400s; naming a missing one: %d %.400s", of.Code, of.Body, missing.Code, missing.Body)
		}
	})
	t.Run("carry of an unseen pass", func(t *testing.T) {
		apitest.WriteHeadOf(t, rig.Database, limitedRepo, 7, work, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
		apitest.MarkCarryBase(t, rig.Database, limitedRepo, 7, apitest.FormerB)
		carry := map[string]any{"check": "unseen", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": "The push changes a comment alone."}
		if body := send(t, limited, http.MethodPost, "/api/v1/issues/"+work+"/result-carries", carry, http.StatusConflict); !strings.Contains(body, "CARRY_SOURCE_HAS_NO_PASS") {
			t.Errorf("the refusal: %s", body)
		}
		send(t, full, http.MethodPost, "/api/v1/issues/"+work+"/result-carries", carry, http.StatusCreated)
	})
	t.Run("a question about the unseen project", func(t *testing.T) {
		token := rig.NamingTokenOf(limited)
		ask := func(project string) map[string]any {
			return map[string]any{"words": "What is open?", "project": project}
		}
		for caller, send := range map[string]func(project string) *httptest.ResponseRecorder{
			"the limited member": func(project string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/going-requests", ask(project), limited)
			},
			"their token that lists it": func(project string) *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPost, "/api/v2/going-requests", ask(project))
			},
		} {
			of, missing := send(unseen), send(apitest.MissingProject)
			if missing.Code != http.StatusNotFound || of.Code != missing.Code || of.Body.String() != missing.Body.String() {
				t.Errorf("%s asks about the unseen project: %d %.400s; about a missing one: %d %.400s", caller, of.Code, of.Body, missing.Code, missing.Body)
			}
		}
		for login, projects := range map[string][]string{limited: {seen}, full: {seen, unseen, apitest.MissingProject}} {
			for _, project := range projects {
				if answer := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/going-requests", ask(project), login); answer.Code != http.StatusCreated {
					t.Errorf("%s asks about %s: %d %.400s, want 201", login, project, answer.Code, answer.Body)
				}
			}
		}

		daemon, nobodys := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, unseen), apitest.LiveJobNamedToken(rig.Caller.Jkt)
		daemon.Person, nobodys.Projects = limited, []string{unseen}
		rig.Broker.Says("the unseen project's daemon", daemon)
		rig.Broker.Says("a token of no person that lists the unseen project", nobodys)
		requireTaken := func(when string) {
			t.Helper()
			for _, token := range []string{rig.NamingTokenOf(full), "the unseen project's daemon", "a token of no person that lists the unseen project"} {
				if answer := rig.Send(t, token, http.MethodPost, "/api/v2/going-requests", ask(unseen)); answer.Code != http.StatusCreated {
					t.Errorf("%s, %s asks about the unseen project: %d %.400s, want 201", when, token, answer.Code, answer.Body)
				}
			}
		}
		requireTaken("while no project is private")
		rig.MakePrivate(t)
		requireTaken("once the project is private")
	})
}
