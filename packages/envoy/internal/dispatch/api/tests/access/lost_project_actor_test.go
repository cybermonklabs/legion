//go:build testhooks

package access_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnActorNamesNoProjectThatItsTokenLost(t *testing.T) {
	t.Parallel()
	for _, loss := range projectLosses() {
		answer := loss.after(loss.answer("a-key"))
		caller, err := ciphertoken.SessionCaller(answer)
		if err != nil {
			t.Fatalf("%s: SessionCaller: %v", loss.name, err)
		}
		actor := core.BrokerSessionActor(caller)
		if actor.Project != nil {
			t.Errorf("%s: its actor names the project %q", loss.name, *actor.Project)
		}
		if !slices.Equal(actor.Credential.Projects, answer.Projects) || actor.Credential.LostProjects != (len(answer.Projects) == 0) {
			t.Errorf("%s: its credential lists %q and lost its list %t, want %q", loss.name, actor.Credential.Projects, actor.Credential.LostProjects, answer.Projects)
		}
		tie, bound := core.TieOf(actor), answer.ProjectScope == ciphertoken.ProjectScopeNamed
		if tie.Tied() != bound || tie.Key() != "" || strings.Contains(tie.Named(), veiledProject) {
			t.Errorf("%s: its credential is bound %t to %q (%s), want bound %t to no key", loss.name, tie.Tied(), tie.Key(), tie.Named(), bound)
		}
		for _, project := range []string{veiledProject, keptProject, ""} {
			if tie.Is(project) || tie.Allows(project) == bound {
				t.Errorf("%s: its binding is to %q %t and leaves it open %t, want no project named and open %t", loss.name, project, tie.Is(project), tie.Allows(project), !bound)
			}
		}
	}
}

func TestALimitedMembersTokenThatLostItsWholeListReachesNoProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	testserver.SeedProject(t, rig, veiledProject, "Veiled")
	seedLossMembers(t, rig.Database, rig.Deps, apitest.BrokerTestProject)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, veiledProject)
	reads := map[string]string{"read-named": ciphertoken.ScopeRead, "read-person": ciphertoken.ScopeRead}
	for _, scope := range []string{ciphertoken.ProjectScopeNamed, ciphertoken.ProjectScopePerson, "read-named", "read-person"} {
		for person, want := range map[string][3]string{
			lossLimitedMember: {veiledProject, "", apitest.BrokerTestProject},
			lossFullMember:    {apitest.BrokerTestProject + " " + veiledProject, apitest.BrokerTestProject, apitest.BrokerTestProject},
		} {
			answer := personsToken(person, scope)(caller.Jkt)
			if word, reads := reads[scope]; reads {
				answer.Scope = word
			}
			loss := projectLoss{listed: []string{veiledProject}, lost: []string{veiledProject}}
			never := answer
			never.Projects = nil
			for at, told := range []ciphertoken.Introspection{loss.before(answer), loss.after(answer), never} {
				token := strings.Join([]string{person, scope, []string{"before", "after", "never"}[at]}, " ")
				rig.Broker.Says(token, told)
				listed := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/projects", token, nil))
				if listed.Code != http.StatusOK {
					t.Fatalf("%s: list the projects: status=%d body=%s", token, listed.Code, listed.Body.String())
				}
				var keys []string
				for _, project := range apitest.DecodeBody[core.PageForTest[model.Project]](t, listed).Items {
					keys = append(keys, project.Key)
				}
				slices.Sort(keys)
				if got := strings.Join(keys, " "); got != want[at] {
					t.Errorf("%s: the token reads the projects %q, want %q", token, got, want[at])
				}
			}
		}
	}
}
