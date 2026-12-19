// Package legionclaim is Legion's role grammar and claim token as Envoy reads them: the six roles
// of an issue, the grammar a role the deployment defines takes, the one split of a claim token in
// Envoy, and the one split of the project controller's token (CutControllerToken). It imports the
// standard library alone, so each reader of a role or of a token's issue - the secrets broker,
// Dispatch's role holders and its reading of a session's title, the Legion agent registry - takes
// it without the dependencies of any of the others.
package legionclaim

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// Roles are the six Legion roles, in the order of the default steps (claim.Roles,
// LEGION_ROLES in packages/contracts). A role the deployment defines in its settings is a role of
// an issue too (IsRole), and every reader that orders roles puts such a role after the six.
var Roles = []string{"architect", "planner", "implementer", "tester", "reviewer", "merger"}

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

// roleGrammar is the grammar of an issue's role, one of Roles, a role the deployment defines or a
// role the issue's plan defines: the role grammar, which Dispatch's step write takes too
// (internal/dispatch/workflowstore), every name of it but the controller's, sub-owner included.
// The daemon's claim.IsRole also refuses sub-owner, the name it reserves for a task's sub-owner, so
// the daemon builds no token of it. claim.IsRole and isStepRole in packages/contracts both refuse
// the names an issue pod uses for itself (claim.PodNames), which the daemon's loader refuses as a
// role's name, so no claim or step of such a role exists for this package to read. The
// controller's name is of the grammar and is no role of an issue (IsRole).
const roleGrammar = `[a-z][a-z0-9-]{0,31}`

// MaxRoleBytes is the longest name the role grammar takes.
const MaxRoleBytes = 32

// RolePattern is the role grammar as a pattern of a whole name, `^[a-z][a-z0-9-]{0,31}$`: the
// spelling a JSON schema's `pattern` and a check of the database give it. Of its names, every one
// but the controller's is a role of an issue (IsRole).
const RolePattern = `^` + roleGrammar + `$`

var rolePattern = regexp.MustCompile(RolePattern)

// IsRole reports whether role is a role of an issue: one of Roles, a role the deployment defines
// in its settings, or a role the issue's plan defines in a `plan_role` block, a name of
// RolePattern. The controller's name is of the grammar and is the project's, no issue's, so it is
// none. It takes sub-owner, which the daemon's claim.IsRole also refuses, so no token of it is
// built. It is the one rule each reader of an issue's role in Envoy takes.
func IsRole(role string) bool {
	return role != "controller" && rolePattern.MatchString(role)
}

// claimTokenPattern is a Legion claim token of an issue, legion-<project>-<issue project,
// lowercased>-<issue number>-<agent> (the daemon's claim.AgentToken), split by its fields as the
// daemon's claim.Token.Cut splits it: a project token holds no "-", and neither part of an issue
// key does, so the agent's name is everything after the fourth "-" and may hold a "-" of its own
// (code-checker). The controller's token, legion-<project>-controller, names no issue number and
// does not match.
var claimTokenPattern = regexp.MustCompile(`^legion-([a-z0-9]+)-([a-z][a-z0-9]*)-([0-9]+)-(.+)$`)

// CutClaimToken splits a Legion claim token of an issue into the Legion project token it carries,
// the Dispatch issue key it names (upper case, ACME-7) and the name of its agent. The agent's name
// is the role of the agent's first step, one of Roles, a role the deployment defines or a role the
// issue's plan defines, and stays the agent's whatever role its later steps are on, so a token
// whose last part is no role of an issue (IsRole), the controller's name among them, is no claim
// of an issue: ok is false for it and for every token of another shape. It is the one split of a
// claim token in Envoy, which the Legion agent registry's entries and the broker's reading of a
// pod's issue both take.
func CutClaimToken(token string) (project, issue, agent string, ok bool) {
	match := claimTokenPattern.FindStringSubmatch(token)
	if match == nil || !IsRole(match[4]) {
		return "", "", "", false
	}
	return match[1], strings.ToUpper(match[2]) + "-" + match[3], match[4], true
}

// controllerTokenPattern is a Legion project controller's role token, legion-<project>-controller
// (the daemon's claim.ControllerToken), where <project>, its one group, is a Legion project token:
// lower-case letters and digits, as the daemon's claim.ProjectToken spells a project.
var controllerTokenPattern = regexp.MustCompile(`^legion-([a-z0-9]+)-controller$`)

// CutControllerToken reads the Legion project token out of a project controller's role token,
// legion-<project>-controller for a Legion project token <project>: the token the daemon's
// claim.Token.IsController reads back. It names no issue, so CutClaimToken refuses it, and ok is
// false for a token of any other shape, a claim of an issue among them. It is the one split of a
// controller's token in Envoy.
func CutControllerToken(token string) (project string, ok bool) {
	match := controllerTokenPattern.FindStringSubmatch(token)
	if match == nil {
		return "", false
	}
	return match[1], true
}

// notProjectTokenRune is every character a Legion project token drops.
var notProjectTokenRune = regexp.MustCompile(`[^a-z0-9]`)

// ProjectToken is the Legion project token of the Dispatch project project, as the daemon's
// claim.ProjectToken spells it: project lower-cased, every character but a-z and 0-9 dropped
// (INFRA is infra). It is "" for a project that holds no letter or digit, which no daemon serves.
func ProjectToken(project string) string {
	return notProjectTokenRune.ReplaceAllString(strings.ToLower(project), "")
}

// RoleToken is the token of role on issue under the Legion project token project,
// legion-<project>-<issue lower-cased>-<role>, the shape CutClaimToken reads back. It is the one
// builder of a role token in Envoy, which the Legion agent registry's entries and Dispatch's
// collaborators view both take.
func RoleToken(project, issue, role string) string {
	return "legion-" + project + "-" + strings.ToLower(issue) + "-" + role
}
