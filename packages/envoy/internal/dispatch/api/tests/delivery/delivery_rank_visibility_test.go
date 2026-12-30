//go:build testhooks

package delivery_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDeliveryRankRoutesUseTheCallersVisibleProjects(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	if response := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.OtherTestProject, "name": "Other"}); response.Code != http.StatusCreated {
		t.Fatalf("create public project: %d %s", response.Code, response.Body.String())
	}
	b1 := rig.Issue(t, apitest.BrokerTestProject, "b1", nil)
	a1 := rig.Issue(t, apitest.OtherTestProject, "a1", nil)
	b2 := rig.Issue(t, apitest.BrokerTestProject, "b2", nil)
	for key, rank := range map[string]string{b1: "f", a1: "m", b2: "t"} {
		apitest.SetBoardRank(t, rig.Database, key, rank)
	}
	rig.MakePrivate(t)
	const stranger, groupMember, restricted = "bob@example.com", "erin@example.com", "carol@example.com"
	apitest.SeedExec(t, rig.Database, "the readers' member kinds", `
		insert into people (email, member_kind) values ($1, 'full'), ($2, 'full'), ($3, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind
	`, stranger, groupMember, restricted)
	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	if _, _, err := access.PutGroup(t.Context(), tx, rig.Deps.Events, "rank-readers", apitest.BrokerTestPerson, []string{groupMember}, by); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.AddPrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalGroup, "rank-readers", by); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{apitest.BrokerTestProject, apitest.OtherTestProject} {
		if _, _, err := access.AddPrincipal(t.Context(), tx, rig.Deps.Events, project, access.PrincipalPerson, restricted, by); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	const strangerToken, ownerToken, listedToken = "rank-person-without-project-access", "rank-owner-without-listed-projects", "rank-owner-listing-the-private-project"
	for token, person := range map[string]string{strangerToken: stranger, ownerToken: apitest.BrokerTestPerson, listedToken: apitest.BrokerTestPerson} {
		answer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
		answer.Person = person
		if token == listedToken {
			answer.Projects = []string{apitest.PrivateTestProject}
		}
		rig.Broker.Says(token, answer)
	}
	type sender func(*testing.T, string, any) *httptest.ResponseRecorder
	browser := func(person string) sender {
		return func(t *testing.T, path string, body any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, body, "", ""), person))
		}
	}
	credential := func(token string) sender {
		return func(t *testing.T, path string, body any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.Send(t, token, http.MethodPost, path, body)
		}
	}
	routes := []struct {
		name, path string
		body       any
	}{
		{"across", "/delivery-rank", api.DeliveryRankOrderRequestForTest{Issues: []string{a1, b1, b2}}},
		{"project", "/projects/" + apitest.BrokerTestProject + "/delivery-rank", api.DeliveryRankRequestForTest{Returned: []string{}, Starting: []string{b2, b1}}},
	}
	absent := make(map[string]map[string]any, len(routes))
	for _, route := range routes {
		response := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v2"+route.path, route.body)
		if route.name == "across" {
			got := requireDeliveryRankOrder(t, response)
			if want := wantRankOrder(deliveryrank.OrderEntry{Issue: b1}, deliveryrank.OrderEntry{Issue: a1}, deliveryrank.OrderEntry{Issue: b2}); !reflect.DeepEqual(got.Order, want) {
				t.Fatalf("baseline order = %+v, want %+v", got.Order, want)
			}
		} else {
			testserver.RequireDeliveryRank(t, response, apitest.BrokerTestProject, []deliveryrank.BandEntries{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{b1, b2}}})
		}
		absent[route.name] = apitest.DeliveryRankBodyWithoutTime(t, response)
	}
	const hiddenTitle, doneTitle = "Unreadable rank lender", "Unreadable done boundary"
	h := rig.Issue(t, apitest.PrivateTestProject, hiddenTitle, map[string]any{"blocked_by": []string{b2}})
	q := rig.Issue(t, apitest.PrivateTestProject, doneTitle, map[string]any{"blocked_by": []string{b2}})
	apitest.SetBoardRank(t, rig.Database, h, "a")
	apitest.SeedExec(t, rig.Database, "the private boundary", `update issues set status = 'done', closed_at = now() where key = $1`, q)
	apitest.SeedExec(t, rig.Database, "private issue sequences", `update issues set last_seq = 800008123 where key = any($1)`, []string{h, q})
	apitest.SeedExec(t, rig.Database, "private project sequence", `update projects set last_seq = 800009123 where key = $1`, apitest.PrivateTestProject)

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			for _, route := range routes {
				t.Run(route.name, func(t *testing.T) {
					for _, caller := range []struct {
						name string
						send sender
					}{
						{"unscoped_person", browser(stranger)},
						{"unscoped_person_token", credential(strangerToken)},
						{"unscoped_owner_token_without_list", credential(ownerToken)},
						{"scoped_credential", credential(apitest.ScopedToken)},
						{"restricted_member", browser(restricted)},
					} {
						t.Run(caller.name, func(t *testing.T) {
							response := caller.send(t, "/api/"+version+route.path, route.body)
							if response.Code != http.StatusOK {
								t.Fatalf("rank read: %d %s", response.Code, response.Body.String())
							}
							if got := apitest.DeliveryRankBodyWithoutTime(t, response); !reflect.DeepEqual(got, absent[route.name]) {
								t.Errorf("unreadable issues changed the answer: %s; want absent %+v", response.Body.String(), absent[route.name])
							}
							for _, secret := range []string{h, q, apitest.PrivateTestProject, hiddenTitle, doneTitle, "800008123", "800009123"} {
								if strings.Contains(response.Body.String(), secret) {
									t.Errorf("rank answer exposes %q: %s", secret, response.Body.String())
								}
							}
						})
					}
					for _, caller := range []struct {
						name string
						send sender
					}{
						{"unscoped_owner", browser(apitest.BrokerTestPerson)},
						{"unscoped_group_member", browser(groupMember)},
						{"authorized_private_project_token", credential(apitest.NamingToken)},
						{"unscoped_token_listing_private_project", credential(listedToken)},
					} {
						t.Run(caller.name, func(t *testing.T) {
							response := caller.send(t, "/api/"+version+route.path, route.body)
							if route.name == "project" && caller.name == "authorized_private_project_token" {
								apitest.AssertRankRouteRefusal(t, response, http.StatusForbidden, "PROJECT_SCOPE")
								return
							}
							if route.name == "across" {
								got := requireDeliveryRankOrder(t, response)
								want := wantRankOrder(deliveryrank.OrderEntry{Issue: b2, Inherits: true, RankSource: h,
									RankChain: []deliveryrank.RankLink{{Issue: h, BlockedBy: b2}}, RankInputs: []string{h}, DoneBoundary: []string{q}},
									deliveryrank.OrderEntry{Issue: b1}, deliveryrank.OrderEntry{Issue: a1})
								if !reflect.DeepEqual(got.Order, want) {
									t.Fatalf("readable lender: order %+v, want %+v", got.Order, want)
								}
							} else {
								got := testserver.RequireDeliveryRank(t, response, apitest.BrokerTestProject, []deliveryrank.BandEntries{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{b2, b1}}})
								if got.HiddenInputs || len(got.ReadSet.Issues) != 3 || got.ReadSet.Issues[h] != 800008123 || got.ReadSet.Projects[apitest.PrivateTestProject] != 800009123 {
									t.Fatalf("readable lender: read set %+v, hidden %t", got.ReadSet, got.HiddenInputs)
								}
							}
						})
					}
				})
			}
			for _, project := range []string{apitest.PrivateTestProject, apitest.MissingProject} {
				response := browser(stranger)(t, "/api/"+version+"/projects/"+project+"/delivery-rank", api.DeliveryRankRequestForTest{Returned: []string{}, Starting: []string{}})
				apitest.AssertRankRouteRefusal(t, response, http.StatusNotFound, "PROJECT_NOT_FOUND")
				if got := apitest.DeliveryRankBodyWithoutTime(t, response); project == apitest.PrivateTestProject {
					absent["missing_project"] = got
				} else if !reflect.DeepEqual(got, absent["missing_project"]) {
					t.Errorf("missing project answer differs: %+v, want %+v", got, absent["missing_project"])
				}
			}
			var missing deliveryrank.Unread
			for _, key := range []string{apitest.MissingIssue, h} {
				response := browser(stranger)(t, "/api/"+version+"/delivery-rank", api.DeliveryRankOrderRequestForTest{Issues: []string{key}})
				if response.Code != http.StatusOK {
					t.Fatalf("unread issue: %d %s", response.Code, response.Body.String())
				}
				got := apitest.DecodeStrict[api.DeliveryRankOrderUnreadForTest](t, response).Unread
				if key == apitest.MissingIssue {
					missing = got
				} else if got.Code != deliveryrank.RankInputMissing || !reflect.DeepEqual(got, missing) {
					t.Errorf("unreadable issue = %+v, want missing %+v", got, missing)
				}
			}
		})
	}
}

func TestDeliveryRankRoutesRestrictPublicInputsToTheCredentialList(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	b1 := rig.Issue(t, apitest.BrokerTestProject, "b1", nil)
	b2 := rig.Issue(t, apitest.BrokerTestProject, "b2", nil)
	h := rig.Issue(t, apitest.PrivateTestProject, "Public lender outside the credential list", map[string]any{"blocked_by": []string{b2}})
	for key, rank := range map[string]string{h: "a", b1: "m", b2: "z"} {
		apitest.SetBoardRank(t, rig.Database, key, rank)
	}
	apitest.SeedExec(t, rig.Database, "the public projects' owner", `update projects set owner = $1 where key = any($2)`, apitest.BrokerTestPerson, []string{apitest.BrokerTestProject, apitest.PrivateTestProject})
	apitest.SeedExec(t, rig.Database, "a restricted project owner", `update people set member_kind = 'restricted' where email = $1`, apitest.BrokerTestPerson)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Run("across", func(t *testing.T) {
				path := "/api/" + version + "/delivery-rank"
				body := api.DeliveryRankOrderRequestForTest{Issues: []string{b1, b2}}
				got := requireDeliveryRankOrder(t, rig.Send(t, apitest.ScopedToken, http.MethodPost, path, body))
				if want := wantRankOrder(deliveryrank.OrderEntry{Issue: b1}, deliveryrank.OrderEntry{Issue: b2}); !reflect.DeepEqual(got.Order, want) {
					t.Fatalf("restricted credential: %+v, want %+v", got.Order, want)
				}
				control := requireDeliveryRankOrder(t, rig.AsPerson(t, http.MethodPost, path, body))
				if len(control.Order) != 2 || control.Order[0].Issue != b2 || control.Order[0].RankSource != h {
					t.Fatalf("the person's browser did not read the public lender: %+v", control.Order)
				}
				for _, key := range []string{apitest.MissingIssue, h} {
					response := rig.Send(t, apitest.ScopedToken, http.MethodPost, path, api.DeliveryRankOrderRequestForTest{Issues: []string{key}})
					if response.Code != http.StatusOK || apitest.DecodeStrict[api.DeliveryRankOrderUnreadForTest](t, response).Unread.Code != deliveryrank.RankInputMissing {
						t.Fatalf("unreadable public key: %d %s", response.Code, response.Body.String())
					}
				}
			})
			t.Run("project", func(t *testing.T) {
				path := "/api/" + version + "/projects/" + apitest.BrokerTestProject + "/delivery-rank"
				body := api.DeliveryRankRequestForTest{Returned: []string{}, Starting: []string{b2, b1}}
				got := testserver.RequireDeliveryRank(t, rig.Send(t, apitest.ScopedToken, http.MethodPost, path, body), apitest.BrokerTestProject,
					[]deliveryrank.BandEntries{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{b1, b2}}})
				if got.HiddenInputs || len(got.ReadSet.Issues) != 2 || len(got.ReadSet.Projects) != 1 {
					t.Fatalf("unreadable public input was included: %+v", got)
				}
				testserver.RequireDeliveryRank(t, rig.AsPerson(t, http.MethodPost, path, body), apitest.BrokerTestProject,
					[]deliveryrank.BandEntries{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{b2, b1}}})
			})
		})
	}
}

func TestAProjectsCommittedOrderIsTheSameForEveryReader(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	for key, rank := range map[string]string{"PRIV-1": "a", "PUB-1": "m", "PUB-2": "t"} {
		apitest.SeedIssueWriteRow(t, database, key, "", "todo", rank, nil)
	}
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	apitest.RequireTaken(t, "have the highest issue wait for PUB-2", testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/PRIV-1",
		map[string]any{"blocked_by": []string{"PUB-2"}}), http.StatusOK)
	apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
	published := apitest.RankOrderPublications(t, database, "PUB")
	if len(published) != 1 || !slices.Equal(published[0].Payload.RankOrder.Keys, []string{"PUB-2", "PUB-1"}) {
		t.Fatalf("the wait of PRIV-1 published %+v, want the one order [PUB-2 PUB-1]", published)
	}
	for _, person := range []string{"alice", "bob"} {
		response := testserver.IssueWriteRequest(t, mounted, person, http.MethodGet, "/api/v2/projects/PUB/rank-order", nil)
		apitest.RequireTaken(t, "read the committed order as "+person, response, http.StatusOK)
		read, event := apitest.DecodeBody[api.ProjectRankOrderAnswerForTest](t, response), published[0].Payload.RankOrder
		if !slices.Equal(read.Keys, event.Keys) || read.Revision != event.Revision {
			t.Errorf("%s reads the order %v at revision %d, want the published %v at %d", person, read.Keys, read.Revision, event.Keys, event.Revision)
		}
	}
	apitest.RequireTaken(t, "read the order of the hidden project as its member", testserver.IssueWriteRequest(t, mounted, "alice", http.MethodGet, "/api/v2/projects/PRIV/rank-order", nil), http.StatusOK)
	if hidden := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodGet, "/api/v2/projects/PRIV/rank-order", nil); hidden.Code != http.StatusNotFound {
		t.Errorf("the order of a hidden project answers %d %s, want 404", hidden.Code, hidden.Body)
	}
}

func TestADeliveryRankCountsABlockerItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	for key, seed := range map[string]struct{ status, rank string }{
		"PRIV-1": {"todo", "z"}, "PUB-1": {"in_progress", "n"}, "PUB-2": {"todo", "m"}, "PUB-3": {"todo", "a"},
	} {
		apitest.SeedIssueWriteRow(t, database, key, "", seed.status, seed.rank, nil)
	}
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	order := func(person string) (across, line []string) {
		t.Helper()
		response := testserver.IssueWriteRequest(t, mounted, person, http.MethodPost, "/api/v2/delivery-rank", map[string]any{"issues": []string{"PUB-1", "PUB-2"}})
		apitest.RequireTaken(t, "rank the two issues as "+person, response, http.StatusOK)
		for _, entry := range apitest.DecodeBody[struct {
			Order []deliveryrank.OrderEntry `json:"order"`
		}](t, response).Order {
			across = append(across, entry.Issue)
		}
		response = testserver.IssueWriteRequest(t, mounted, person, http.MethodPost, "/api/v2/projects/PUB/delivery-rank",
			api.DeliveryRankRequestForTest{Returned: []string{}, Starting: []string{"PUB-1", "PUB-2"}})
		apitest.RequireTaken(t, "rank the project's line as "+person, response, http.StatusOK)
		return across, apitest.DecodeBody[api.DeliveryRankDecisionForTest](t, response).Bands[0].Starting
	}
	require := func(what string, want ...string) {
		t.Helper()
		for _, person := range []string{"alice", "bob"} {
			if across, line := order(person); !slices.Equal(across, want) || !slices.Equal(line, want) {
				t.Errorf("%s, %s reads the order %v and the line %v, want %v", what, person, across, line, want)
			}
		}
	}
	apitest.RequireTaken(t, "give both issues the rank of PUB-3", testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/PUB-3",
		map[string]any{"blocked_by": []string{"PUB-1", "PUB-2"}}), http.StatusOK)
	require("while nothing blocks the started issue", "PUB-1", "PUB-2")
	apitest.RequireTaken(t, "have the started issue wait for PRIV-1", testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/PUB-1",
		map[string]any{"blocked_by": []string{"PRIV-1"}}), http.StatusOK)
	apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
	require("while a hidden issue blocks the started one", "PUB-2", "PUB-1")
}
