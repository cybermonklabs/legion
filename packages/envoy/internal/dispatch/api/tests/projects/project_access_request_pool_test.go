//go:build testhooks

package projects_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	accessOpen, accessHidden, accessMissing = "OPEN", "HIDDEN", "NOSUCH"
	accessNewcomer, accessLimitedElsewhere  = "grace@example.com", "dave@example.com"
)

type accessSender = func(method, path string, body any) *httptest.ResponseRecorder

type accessCaller struct {
	name string
	send accessSender
}

type accessServer struct {
	testserver.AccessFixture
	rig     *testserver.BrokerTokenRig
	signs   *testserver.BrokerCaller
	callers []accessCaller
}

func newAccessServer(t *testing.T, register testserver.RegisterServer) *accessServer {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Admins: []string{apitest.AccessAdmin}, PrivateSwitch: []string{accessOpen, accessHidden}, Register: register,
		AwaitPrivateListed: func(context.Context, string) (string, error) { return model.ProjectPrivate, nil },
	})
	served := &accessServer{
		AccessFixture: testserver.AccessFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps}, rig: rig, signs: testserver.NewBrokerCaller(t),
	}
	people := []string{apitest.AccessOwner, apitest.AccessAdmin, apitest.AccessFull, apitest.AccessRestricted, accessLimitedElsewhere}
	for _, email := range people {
		testserver.SeedMember(t, served.Database, served.Deps, email, "full", "")
	}
	served.Project(t, accessOpen)
	served.Project(t, accessHidden)
	for _, on := range [][2]string{{apitest.AccessRestricted, accessOpen}, {apitest.AccessRestricted, accessHidden}, {accessLimitedElsewhere, accessOpen}} {
		testserver.SeedMember(t, served.Database, served.Deps, on[0], "full", on[1])
	}
	served.MakePrivate(t, accessHidden)

	for at, name := range []string{"the owner", "an administrator on no list", "a full member on no list", "a member on both lists", "a member on the public project's list"} {
		served.callers = append(served.callers, accessCaller{name, func(method, path string, body any) *httptest.ResponseRecorder {
			return served.Send(t, method, path, body, people[at])
		}})
	}
	mayApprove := func(session string) ciphertoken.Introspection {
		answer := apitest.SignInApproveAnswer(served.signs.Jkt)
		answer.Session = session
		return answer
	}
	served.addAgent(t, "the owner's agent", mayApprove("ses_owner"), apitest.AccessOwner, accessOpen, accessHidden)
	served.addAgent(t, "an administrator's agent that lists the public project", mayApprove("ses_admin"), apitest.AccessAdmin, accessOpen)
	served.addAgent(t, "the agent of a full member on no list that lists the private project", mayApprove("ses_full"), apitest.AccessFull, accessHidden)
	served.addAgent(t, "the agent of a member on both lists", mayApprove("ses_listed"), apitest.AccessRestricted, accessHidden)
	served.addAgent(t, "the private project's daemon", testserver.LiveDaemonTokenOf(served.signs.Jkt, accessHidden), apitest.AccessFull, accessHidden)
	return served
}

func (served *accessServer) addAgent(t *testing.T, name string, answer ciphertoken.Introspection, person string, projects ...string) {
	t.Helper()
	answer.Person, answer.Projects = person, projects
	served.rig.Broker.Says(name, answer)
	served.callers = append(served.callers, accessCaller{name, func(method, path string, body any) *httptest.ResponseRecorder {
		return served.rig.Serve(served.signs.Presenting(t, method, path, name, body))
	}})
}

func accessPath(project, rest string) string { return "/api/v2/projects/" + project + "/access" + rest }

func (served *accessServer) limit(t *testing.T) {
	t.Helper()
	served.MakeRestricted(t, apitest.AccessRestricted)
	served.MakeRestricted(t, accessLimitedElsewhere)
}

func (served *accessServer) kept(t *testing.T) []string {
	t.Helper()
	var kept []string
	if err := served.Database.Pool.QueryRow(t.Context(), `
		select array(select 'project ' || (to_jsonb(p) - array['created_at', 'updated_at'])::text from projects p where p.key = any($1) order by p.key)
			|| array(select 'listed ' || (to_jsonb(a) - 'added_at')::text from project_access a where a.project_key = any($1) order by a.project_key, a.principal_kind, a.principal)
			|| array(select 'switch ' || (to_jsonb(s) - array['revision', 'asked_at'])::text from project_privacy_preparations s where s.project_key = any($1) order by s.project_key, s.revision)
			|| array(select 'event ' || jsonb_build_object('type', e.type, 'seq', e.seq, 'actor', e.actor, 'payload', e.payload - 'created_at', 'notify', e.notify,
					'project', e.project_key, 'subject', e.subject_project, 'owner', e.owner, 'parties', e.parties, 'targets', e.target_project_keys,
					'target parties', e.target_parties, 'writer project', e.writer_project, 'change', to_jsonb(c) - 'event_id')::text
				from events e left join project_access_changes c on c.event_id = e.id where e.project_key = any($1) order by e.id)
			|| array(select 'revoked ' || r.email || ' ' || r.generation from machine_login_revocations r order by r.email)
			|| array(select 'reached ' || (to_jsonb(r) - 'first_at')::text from session_reached_projects r order by r.session_id, r.project_key)
	`, []string{accessOpen, accessHidden}).Scan(&kept); err != nil {
		t.Fatalf("read what the writes of the projects stored: %v", err)
	}
	return kept
}

func storedApart(got, want []string) string {
	apart := func(rows, others []string) string {
		return strings.Join(slices.DeleteFunc(slices.Clone(rows), func(row string) bool { return slices.Contains(others, row) }), "\n")
	}
	return fmt.Sprintf("%d rows, of which the other lacks\n%s\nand without a request pool %d rows, of which the other lacks\n%s",
		len(got), apart(got, want), len(want), apart(want, got))
}

// TestAProjectsAccessAnswersTheSameOnTheRequestPool sends each read and write of a project's access to a server beside a request
// pool and to one without it, where the same statements run as the tables' owner: with row security off, with it off and two
// members limited, and with it on. Each caller gets the same answers from both servers, and both store the same, but for times,
// numbers of events, and the two columns that say who wrote an event, which the system pool leaves empty. So an administrator on
// no list still reads and changes the access of a private project, whose row the policies hide from them, and a full member on no
// list gets what a missing project gives. The database role shows that the statements of each route went through the request pool.
func TestAProjectsAccessAnswersTheSameOnTheRequestPool(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	before := newAccessServer(t, nil)
	beside := newAccessServer(t, testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest))

	eventIDs, notOfAKey := regexp.MustCompile(`"event_ids":\[[0-9,]*\]`), regexp.MustCompile(`[^A-Za-z0-9]+`)
	answered := func(answer *httptest.ResponseRecorder) string {
		return http.StatusText(answer.Code) + " " + eventIDs.ReplaceAllString(answer.Body.String(), "")
	}
	limit := func() { before.limit(t); beside.limit(t) }
	testserver.InEachRowSecurityState(t, beside.Database, &roles, limit, func(state testserver.RowSecurityState) {
		both := func(at int, method, path string, body any) *httptest.ResponseRecorder {
			t.Helper()
			want, got := before.callers[at].send(method, path, body), beside.callers[at].send(method, path, body)
			if answered(got) != answered(want) {
				t.Errorf("while %s, %s %s %v by %s answers %d %s, and without a request pool %d %s",
					state.Name, method, path, body, beside.callers[at].name, got.Code, got.Body, want.Code, want.Body)
			}
			return got
		}
		const administrator = 1
		for at, caller := range beside.callers {
			for _, project := range []string{accessMissing, accessOpen, accessHidden} {
				for _, call := range []struct {
					method, rest string
					body         any
				}{
					{http.MethodGet, "", nil},
					{http.MethodPut, "/persons/" + accessNewcomer, nil},
					{http.MethodPut, "/persons/" + accessNewcomer, nil},
					{http.MethodDelete, "/persons/" + apitest.AccessRestricted, nil},
					{http.MethodPut, "/persons/" + apitest.AccessRestricted, nil},
					{http.MethodDelete, "/persons/" + accessNewcomer, nil},
					{http.MethodPut, "", map[string]any{"visibility": model.ProjectPublic}},
					{http.MethodPut, "", map[string]any{"visibility": model.ProjectPrivate}},
					{http.MethodPut, "", map[string]any{"owner": apitest.AccessRestricted}},
					{http.MethodPut, "", map[string]any{"owner": apitest.AccessFull}},
				} {
					both(at, call.method, accessPath(project, call.rest), call.body)
				}
				visibility := model.ProjectPublic
				switch project {
				case accessMissing:
					continue
				case accessHidden:
					visibility = model.ProjectPrivate
				}
				restored := both(administrator, http.MethodPut, accessPath(project, ""), map[string]any{"owner": apitest.AccessOwner, "visibility": visibility})
				apitest.WantAccess(t, "while "+state.Name+", the administrator gives "+project+" back", restored, http.StatusOK, apicode.Code{})
			}
			if want, got := before.kept(t), beside.kept(t); !slices.Equal(got, want) {
				t.Errorf("while %s, the writes of %s leave %s", state.Name, caller.name, storedApart(got, want))
			}
		}

		record := beside.Send(t, http.MethodGet, accessPath(accessHidden, ""), nil, apitest.AccessAdmin)
		apitest.WantAccess(t, "while "+state.Name+", the administrator reads the private project's access", record, http.StatusOK, apicode.Code{})
		if read := apitest.DecodeBody[model.ProjectAccess](t, record); read.Owner != apitest.AccessOwner || read.Visibility != model.ProjectPrivate {
			t.Errorf("while %s, the administrator reads %+v, want it private and owned by %s", state.Name, read, apitest.AccessOwner)
		}
		hidden := beside.Send(t, http.MethodGet, accessPath(accessHidden, ""), nil, apitest.AccessFull)
		missing := beside.Send(t, http.MethodGet, accessPath(accessMissing, ""), nil, apitest.AccessFull)
		apitest.WantAccess(t, "while "+state.Name+", a full member on no list reads it", hidden, http.StatusNotFound, apicode.ProjectNotFound)
		if got := strings.ReplaceAll(hidden.Body.String(), accessHidden, accessMissing); got != missing.Body.String() {
			t.Errorf("while %s, a full member on no list gets %s, want what a missing project gives, %s", state.Name, hidden.Body, missing.Body)
		}

		state.RequireRole(t, http.MethodGet, func() {
			beside.Send(t, http.MethodGet, accessPath(accessHidden, ""), nil, apitest.AccessAdmin)
		})
		for _, write := range []struct {
			method, rest string
			body         any
		}{
			{http.MethodPut, "/persons/" + accessNewcomer, nil},
			{http.MethodDelete, "/persons/" + accessNewcomer, nil},
			{http.MethodPut, "", map[string]any{"visibility": model.ProjectPrivate}},
		} {
			state.RequireRole(t, write.method+" "+write.rest, func() {
				key := notOfAKey.ReplaceAllString(state.Name+write.method+write.rest, "-")
				send := func() *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, beside.Handler, write.method, accessPath(accessHidden, write.rest), write.body, apitest.AccessAdmin, key)
				}
				first := send()
				apitest.WantAccess(t, "while "+state.Name+", the administrator's "+write.method+" "+write.rest, first, http.StatusOK, apicode.Code{})
				kept := beside.kept(t)
				if again := send(); again.Code != first.Code || again.Body.String() != first.Body.String() || !slices.Equal(beside.kept(t), kept) {
					t.Errorf("while %s, %s %s sent again under its key answers %d %s and leaves %d rows, want the kept answer %s and %d rows",
						state.Name, write.method, write.rest, again.Code, again.Body, len(beside.kept(t)), first.Body, len(kept))
				}
			})
		}
		for _, write := range []string{http.MethodPut, http.MethodDelete} {
			before.Send(t, write, accessPath(accessHidden, "/persons/"+accessNewcomer), nil, apitest.AccessAdmin)
		}
	})
}

// TestAProjectsAccessRecordIsHeldToTheGrantsOfItsOwnSnapshot takes the project from a reader after the router has let their
// read in, on a server without a request pool and on one beside it. The route reads what its caller sees again in the snapshot
// of the record, so the reader gets what a missing project gives, and the project's owner still gets the record.
func TestAProjectsAccessRecordIsHeldToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	for name, onRequests := range map[string]bool{"on the server's own pool": false, "on the request pool": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			options := testserver.TestServerOptions{Tracer: hook}
			if onRequests {
				options.Register = testserver.BesideRequests(t, func() *storetest.RequestRoles { return &storetest.RequestRoles{} }, storetest.RequestAsReleased, api.RegisterForTest)
			}
			rig := testserver.NewPrivateProjectRig(t, options)
			apitest.SeedSnapshotReader(t, rig.Database)
			read := func(project, person string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, accessPath(project, ""), nil, person)
			}
			apitest.RequireTaken(t, "the reader's read while the project is public", read(apitest.PrivateTestProject, apitest.SnapshotReader), http.StatusOK)
			missing := strings.ReplaceAll(read(accessMissing, apitest.SnapshotReader).Body.String(), accessMissing, apitest.PrivateTestProject)

			hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
			hook.Armed.Store(true)
			lost := read(apitest.PrivateTestProject, apitest.SnapshotReader)
			if !hook.Ran.Load() {
				t.Fatalf("the read asked nothing of what its caller sees, so nothing was taken from them: %d %s", lost.Code, lost.Body)
			}
			if lost.Code != http.StatusNotFound || lost.Body.String() != missing {
				t.Errorf("a reader who lost the project after the router's read gets %d %s, want what a missing project gives, 404 %s", lost.Code, lost.Body, missing)
			}
			apitest.RequireTaken(t, "the owner's read", read(apitest.PrivateTestProject, apitest.BrokerTestPerson), http.StatusOK)
		})
	}
}
