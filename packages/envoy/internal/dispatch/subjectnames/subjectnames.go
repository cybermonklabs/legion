// Package subjectnames is Dispatch's one reader of a name it recorded: a session's agent subject
// and a role's topic, in the old form or under any project (contracts.AgentSubject,
// contracts.RoleSubject), in Go and as SQL twins of the same rule. Every reader of
// events.published_destinations, of a fallback copy's destination, of the delivered graph's far
// ends and of the outbox's destination keys reads a name through it, so a copy a later build
// records under the project-token form reads as the copy this build records under the old one.
package subjectnames

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// OldForm is the name subject's destination has in the old form, which a copy's publication id
// and its order key are made of: for a session's agent subject, its legacy twin
// (contracts.LegacyTwin) where it has one; for a role topic that names a claim, the role prefix
// and the claim's key (RoleClaim), which is the old form for every claim keyed by its bare role and
// the name itself for a free-form role under a project, the listener's claim of that project and
// another destination; and subject itself for every other name. An issue's two forms are two
// destinations of its event, each stored under its own name, so neither is the other's old form.
func OldForm(subject string) string {
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		if twin, ok := contracts.LegacyTwin(subject); ok {
			return twin
		}
		return subject
	}
	if claim, ok := RoleClaim(subject); ok {
		return contracts.RoleTopicPrefix + claim
	}
	return subject
}

// AgentSession is the session an agent subject names in either form, and false for a name that
// names none: another family, more than one token past a project, an empty session or a wildcard.
func AgentSession(subject string) (string, bool) {
	session, found := strings.CutPrefix(OldForm(subject), contracts.AgentTopicPrefix)
	if !found || session == "" || session == "*" || session == ">" || strings.Contains(session, ".") {
		return "", false
	}
	return session, true
}

// RoleClaim is the key of the claim a role topic names, the key the listener reads the topic by
// (store.RoleClaimKeyOf, through contracts.RoleClaimOf): the bare role for a Legion role in either
// form and for a free-form role in the old form or under NoProject, and <project>.<role> for a
// free-form role under a project. Like the listener it takes that key whether or not RoleClaimOf
// refuses the name's project, so a Legion role named under another project reads as its own claim.
// It is false for another family, an empty name and a name holding a wildcard.
func RoleClaim(subject string) (string, bool) {
	name, found := strings.CutPrefix(subject, contracts.RoleTopicPrefix)
	if !found || name == "" || strings.ContainsAny(name, "*>") {
		return "", false
	}
	claim, _ := contracts.RoleClaimOf(name)
	return claim.Key, true
}

// RoleForms is every role topic a build can record for the claim key: the topic of the key itself
// and, for a bare key, the role under the project it works for (contracts.RoleProject, NoProject
// for a free-form role). A Legion role named under another project or under NoProject is left out:
// RoleClaimOf refuses it and the listener's role lane drops it, so no build records one.
func RoleForms(key string) []string {
	forms := []string{contracts.RoleTopicPrefix + key}
	if !strings.Contains(key, ".") {
		forms = append(forms, contracts.RoleSubject(contracts.RoleProject(key), key))
	}
	return forms
}

// AgentForms is every agent subject a build can record for session: the old form, the form under
// NoProject and the form under each of projects.
func AgentForms(session string, projects []string) []string {
	forms := make([]string, 0, len(projects)+2)
	forms = append(forms, contracts.LegacyAgentSubject(session), contracts.AgentSubject(contracts.NoProject, session))
	for _, project := range projects {
		forms = append(forms, contracts.AgentSubject(project, session))
	}
	return forms
}

// projectKey is contracts.ProjectKeyPattern without its anchors, for a pattern that holds it among
// other tokens.
var projectKey = strings.TrimSuffix(strings.TrimPrefix(contracts.ProjectKeyPattern, "^"), "$")

// prefixPattern is a regular expression that matches prefix at the start of a name.
func prefixPattern(prefix string) string {
	return "^" + strings.ReplaceAll(prefix, ".", `\.`)
}

// agentNamePattern matches an agent subject of one session token in either form: the old form, or
// a project position (a project key, NoProject or a wildcard over every project, as
// contracts.LegacyTwin reads it) and the session.
var agentNamePattern = prefixPattern(contracts.AgentTopicPrefix) + `((` + projectKey + `|` + contracts.NoProject + `|\*)\.)?[^.]+$`

// AgentSessionSQL is AgentSession as an SQL expression over the subject expr: the session, or null
// for a name that names none. The session is the subject's last token in either form.
func AgentSessionSQL(expr string) string {
	session := `split_part(` + expr + `, '.', -1)`
	return `(case when ` + expr + ` ~ '` + agentNamePattern + `' and ` + session + ` not in ('*', '>') then ` + session + ` end)`
}

// RoleClaimSQL is RoleClaim as an SQL expression over the subject expr, by contracts.RoleClaimOf's
// rule: the key, or null for another family, an empty name or one holding a wildcard. One token
// after the prefix is the role itself. Two tokens whose first is NoProject or a project key give
// the bare role when the first is NoProject or the role is a Legion role whose token is a project's
// (contracts.RoleProject), and <project>.<role> otherwise. Any other shape is the name after the
// prefix, as contracts.CanonicalRole reads it.
func RoleClaimSQL(expr string) string {
	prefix := prefixPattern(contracts.RoleTopicPrefix)
	name := `regexp_replace(` + expr + `, '` + prefix + `', '')`
	first, role := `split_part(`+name+`, '.', 1)`, `split_part(`+name+`, '.', 2)`
	legionRole := `(` + role + ` ~ '^legion-[a-z0-9]+-.' and upper(split_part(` + role + `, '-', 2)) ~ '` + contracts.ProjectKeyPattern + `')`
	return `(case
		when ` + expr + ` !~ '` + prefix + `' or ` + name + ` = '' or ` + name + ` ~ '[*>]' then null
		when ` + name + ` ~ '^(` + contracts.NoProject + `|` + projectKey + `)\.[^.]+$'
		     and (` + first + ` = '` + contracts.NoProject + `' or ` + legionRole + `) then ` + role + `
		else ` + name + `
	end)`
}
