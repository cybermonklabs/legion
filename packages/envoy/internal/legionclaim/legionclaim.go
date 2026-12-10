// Package legionclaim is Legion's role grammar and claim token as Envoy reads them: the six roles
// of an issue, the grammar a role the deployment defines takes, the names the daemon reserves, and
// the one split of a claim token in Envoy. Legion's six, the grammar, the reserved names and the
// one test of a role of an issue (Roles, RolePattern, ReservedRoleNames, IsIssueRole) are generated
// from the daemon's role catalog (catalog_generated.go, which packages/contracts/scripts/gen-go.ts
// writes from packages/contracts/fixtures/daemon-api/role-catalog.json), so they are the daemon's
// own claim.Roles and claim.IsRole. It imports the standard library alone, so each reader of a role
// or of a token's issue - the secrets broker, Dispatch's role holders and its reading of a
// session's title, the Legion agent registry - takes it without the dependencies of any of the
// others.
package legionclaim

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// CompareRoles orders two roles of an issue as every reader of an issue's roles lists them:
// Legion's six in the order of Roles, then every other role by name. It answers as cmp.Compare
// does: negative where a comes first, positive where b does, and zero for one role.
func CompareRoles(a, b string) int {
	return cmp.Or(cmp.Compare(roleRank(a), roleRank(b)), strings.Compare(a, b))
}

// roleRank is role's place in Roles, every other role after the six.
func roleRank(role string) int {
	if rank := slices.Index(Roles, role); rank >= 0 {
		return rank
	}
	return len(Roles)
}

// MaxRoleBytes is the longest name the role grammar (RolePattern) takes.
const MaxRoleBytes = 32

// claimTokenPattern is a Legion claim token of an issue, legion-<project>-<issue project,
// lowercased>-<issue number>-<agent> (the daemon's claim.AgentToken), split by its fields as the
// daemon's claim.Token.Cut splits it: a project token holds no "-", and neither part of an issue
// key does, so the agent's name is everything after the fourth "-" and may hold a "-" of its own
// (code-checker). The controller's token, legion-<project>-controller, names no issue number and
// does not match.
var claimTokenPattern = regexp.MustCompile(`^legion-([a-z0-9]+)-([a-z][a-z0-9]*)-([0-9]+)-(.+)$`)

// CutClaimToken splits a Legion claim token of an issue into the Legion project token it carries,
// the Dispatch issue key it names (upper case, ACME-7) and the name of its agent. The agent's name
// is the role of the agent's first step, one of Roles or a role the deployment defines, and stays
// the agent's whatever role its later steps are on, so a token whose last part is no role of an
// issue (IsIssueRole), a name the daemon reserves among them, is no claim of an issue: ok is false
// for it and for every token of another shape, as the daemon's claim.Token.Cut answers. It is the
// one split of a claim token in Envoy, which the Legion agent registry's entries and the broker's
// reading of a pod's issue both take.
func CutClaimToken(token string) (project, issue, agent string, ok bool) {
	match := claimTokenPattern.FindStringSubmatch(token)
	if match == nil || !IsIssueRole(match[4]) {
		return "", "", "", false
	}
	return match[1], strings.ToUpper(match[2]) + "-" + match[3], match[4], true
}

// RoleToken is the token of role on issue under the Legion project token project,
// legion-<project>-<issue lower-cased>-<role>, the shape CutClaimToken reads back. It is the one
// builder of a role token in Envoy, which the Legion agent registry's entries and Dispatch's
// collaborators view both take.
func RoleToken(project, issue, role string) string {
	return "legion-" + project + "-" + strings.ToLower(issue) + "-" + role
}
