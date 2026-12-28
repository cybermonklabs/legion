package legionclaim

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

var Roles = []string{"architect", "planner", "implementer", "tester", "reviewer", "merger"}

func CompareRoles(a, b string) int {
	return cmp.Or(cmp.Compare(roleRank(a), roleRank(b)), strings.Compare(a, b))
}

func roleRank(role string) int {
	if rank := slices.Index(Roles, role); rank >= 0 {
		return rank
	}
	return len(Roles)
}

const roleGrammar = `[a-z][a-z0-9-]{0,31}`

const MaxRoleBytes = 32

const RolePattern = `^` + roleGrammar + `$`

var rolePattern = regexp.MustCompile(RolePattern)

func IsRole(role string) bool {
	return role != "controller" && rolePattern.MatchString(role)
}

var claimTokenPattern = regexp.MustCompile(`^legion-([a-z0-9]+)-([a-z][a-z0-9]*)-([0-9]+)-(.+)$`)

func CutClaimToken(token string) (project, issue, agent string, ok bool) {
	match := claimTokenPattern.FindStringSubmatch(token)
	if match == nil || !IsRole(match[4]) {
		return "", "", "", false
	}
	return match[1], strings.ToUpper(match[2]) + "-" + match[3], match[4], true
}

var controllerTokenPattern = regexp.MustCompile(`^legion-([a-z0-9]+)-controller$`)

func CutControllerToken(token string) (project string, ok bool) {
	match := controllerTokenPattern.FindStringSubmatch(token)
	if match == nil {
		return "", false
	}
	return match[1], true
}

func RoleToken(project, issue, role string) string {
	return "legion-" + project + "-" + strings.ToLower(issue) + "-" + role
}
