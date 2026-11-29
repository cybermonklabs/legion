package api

// v2_role_holders.go is an issue's role holders under /api/v2: the routes #4228 added to
// /api/v1 before /api/v2's change merged (testdata/v1-only-routes.txt), answered at
// /api/v2/issues/{key}/role-holder-set, a singleton of the issue whose PUT replaces it whole. A
// singleton that holds a set is named the singular of the plural /api/v1 named it by, and -set
// (the architect's ruling, dispatch://INFRA-4071/comment/fa6c9d57-e6a5-462b-8d95-063e5b48b163),
// so the name is singular, as R1.1 of dispatch://INFRA-2946/spec names a singleton, and a reader
// of the /api/v1 name can tell it.

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
)

// issueRoleHoldersText is what the role-holder routes' descriptions say of the set they answer.
const issueRoleHoldersText = "holders, each {role, session, claim, works_step, recorded_at}, claim the " +
	"Legion claim token the session holds its role by (empty where the publication named none) and " +
	"works_step whether that claim works the role's step: Legion's six roles in workflow order and then " +
	"each other role, a role the deployment or the issue's plan defines, by name, the sessions of one role " +
	"by session, since a role can have more than one session; [] when no session holds a role"

// putIssueRoleHoldersV2 answers PUT /api/v2/issues/{key}/role-holder-set: the publication PUT
// /api/v1/issues/{key}/role-holders makes (putIssueRoleHoldersFrom), once the no-op rule of
// dispatch://INFRA-4071/spec R8 has found the body is a change. The set records no setter,
// so a body naming the stored set answers it and
// writes nothing (noSetterRecorded), once the core has refused the writers a write refuses, asked
// the proof a write would ask for and found the project marked and each holder's daemon_proven
// what the write would write (putIssueRoleHoldersFrom). A holder is its role, its session, its
// claim and whether that claim works the role's step, so a body that changes only a claim or a
// works_step is a change. The body and the stored set are each put in one order, by role and then
// by session, before they are compared, since the body names a set and its order says nothing: a
// role can have more than one session, and a session holds one role.
func (s *server) putIssueRoleHoldersV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[issueRoleHoldersInput](r)
	byRole := func(left, right issueRoleHolder) int {
		return cmp.Or(strings.Compare(left.Role, right.Role), strings.Compare(left.Session, right.Session))
	}
	s.putIssueRoleHoldersFrom(w, r, body, func(stored issueRoleHolders) bool {
		sent := body
		ordered := slices.SortedFunc(slices.Values(*body.Holders), byRole)
		sent.Holders = &ordered
		held := make([]issueRoleHolder, len(stored.Holders))
		for index, holder := range stored.Holders {
			held[index] = issueRoleHolder{Role: holder.Role, Session: holder.Session, Claim: holder.Claim, WorksStep: holder.WorksStep}
		}
		slices.SortFunc(held, byRole)
		present := sent
		present.Holders = &held
		return putChangesNothing(sent, present, noSetterRecorded, "")
	})
}
