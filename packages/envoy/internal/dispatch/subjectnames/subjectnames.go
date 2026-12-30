// Package subjectnames is Dispatch's one rule for a name it recorded: a session's agent subject, in
// the old form or under any project (contracts.AgentSubject), Dispatch's form of a session's copy
// (native.DispatchAgentSubject) and a role's topic in either form (contracts.RoleSubject), in Go and
// as SQL twins of the same rule. Every reader of events.published_destinations, of a fallback copy's
// destination, of the delivered graph's far ends and of the outbox's destination keys reads a name
// through it, so a copy a later build records on another form reads as the copy this build records
// on the old one.
package subjectnames

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RoleTopic is the topic that Dispatch sends to role on. Each sender takes it from here, so that the
// form of the name changes for all of them at once.
func RoleTopic(role string) string {
	return contracts.RoleTopic(role)
}

// OldForm is the name subject's destination has in the old form, which a copy's publication id
// and its order key are made of: for a session's agent subject, its legacy twin
// (contracts.LegacyTwin) where it has one; for Dispatch's form of a session's copy, that session's
// agent subject; for a role topic that names a claim, the role prefix and the claim's key
// (RoleClaim), which is the old form for every claim keyed by its bare role and the name itself for
// a free-form role under a project, the listener's claim of that project and another destination;
// and subject itself for every other name. An issue's two forms are two destinations of its event,
// each stored under its own name, so neither is the other's old form. The one subject of an issue,
// project or document event, or of a Legion record, of a private project has its public form under
// the project as its old form, so that the event has one identity across a change of visibility.
//
// A copy sent on another form of a session's or a role's name, Dispatch's form included, keeps the
// old form's publication id, so the stream drops the second of the two copies that two builds send
// while a release rolls.
func OldForm(subject string) string {
	if contracts.IsPrivateDispatchEventSubject(subject) {
		return contracts.PublicForm(subject)
	}
	if form, ok := contracts.PerSessionFormOf(subject); ok && form.Kind == contracts.PerSessionFormDispatch {
		return contracts.LegacyAgentSubject(form.Session)
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		if twin, ok := contracts.LegacyTwin(subject); ok {
			return twin
		}
		return subject
	}
	if claim, ok := RoleClaim(subject); ok {
		return contracts.RoleTopic(claim)
	}
	return subject
}

// AgentSession is the session that an agent subject in either form, or Dispatch's form of a
// session's copy, names. It is false for a name that names none: another family, more than one
// token past a project, an empty session or a wildcard.
func AgentSession(subject string) (string, bool) {
	session, found := strings.CutPrefix(OldForm(subject), contracts.AgentTopicPrefix)
	if !found || session == "" || session == "*" || session == ">" || strings.Contains(session, ".") {
		return "", false
	}
	return session, true
}

// OtherAgentForms is every name but the old form of its agent subject that a copy of session's can be
// recorded on: that subject, and Dispatch's form of the copy, under NoProject and under each of
// projects. No build publishes on a wildcard project, so its form is left out. It holds only names
// AgentSession reads as session, none past the longest subject the bus publishes on. A route passes
// it an id of any length, so it builds and splits no form of an id longer than that.
func OtherAgentForms(session string, projects []string) []string {
	if len(session) > contracts.SubjectMaxBytes {
		return nil
	}
	forms := make([]string, 0, 2*len(projects)+2)
	add := func(form string) {
		if named, ok := AgentSession(form); ok && named == session && len(form) <= contracts.SubjectMaxBytes {
			forms = append(forms, form)
		}
	}
	for _, project := range append([]string{contracts.NoProject}, projects...) {
		add(contracts.AgentSubject(project, session))
		if form, err := native.DispatchAgentSubject(project, session); err == nil {
			add(form)
		}
	}
	return forms
}

// SessionOfSubject is the session whose own subject the given subject is: one AgentSession reads,
// or another of its per-session forms (contracts.PerSessionFormOf). The outbox sends nothing on
// those others, so a reader of what it sent reads AgentSession, and a reader of every copy a session
// was recorded to have reads this.
func SessionOfSubject(subject string) (string, bool) {
	if session, ok := AgentSession(subject); ok {
		return session, true
	}
	form, ok := contracts.PerSessionFormOf(subject)
	return form.Session, ok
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

var projectKey = strings.TrimSuffix(strings.TrimPrefix(contracts.ProjectKeyPattern, "^"), "$")

func inFamily(expr, prefix string) string {
	return `starts_with(` + expr + `, '` + prefix + `')`
}

func afterPrefix(expr, prefix string) string {
	return `substr(` + expr + `, ` + strconv.Itoa(len(prefix)+1) + `)`
}

// dispatchFormSessionSQL is the SQL expression of the session that expr, a SQL expression of a
// subject, names as Dispatch's form of a session's copy: the session of a subject
// native.ParseDispatchAgentSubject accepts, and null for every other subject. deliveryaudit's
// comments.sql, a script psql runs, holds its text for d.subject.
func dispatchFormSessionSQL(expr string) string {
	session := `split_part(` + expr + `, '.', -1)`
	return `(case when ` + expr + ` ~ '^` + regexp.QuoteMeta(native.DispatchAgentPrefix) +
		`(?:` + regexp.QuoteMeta(contracts.NoProject) + `|` + projectKey + `)\.` + native.SessionIDShape + `$' and octet_length(` +
		session + `) <= ` + strconv.Itoa(native.NativeSessionIDMaxBytes) + ` then ` + session + ` end)`
}

// AgentSessionSQL is AgentSession as an SQL expression over the subject expr: the session, or null
// for a name that names none. The session is an agent subject's last token in either form.
//
// Its readers evaluate it for every destination of the events they read, and a pattern costs many
// times what the other tests do. So the CASE takes the family by its fixed prefix, and an agent
// subject of one token meets no pattern. RoleClaimSQL does the same.
func AgentSessionSQL(expr string) string {
	name := afterPrefix(expr, contracts.AgentTopicPrefix)
	session := `split_part(` + name + `, '.', -1)`
	return `(case
		when ` + inFamily(expr, contracts.AgentTopicPrefix) + ` then case
			when ` + session + ` in ('', '*', '>') then null
			when strpos(` + name + `, '.') = 0 then ` + name + `
			when ` + name + ` ~ '^(` + projectKey + `|` + contracts.NoProject + `|\*)\.[^.]+$' then ` + session + `
		end
		when ` + inFamily(expr, native.DispatchAgentPrefix) + ` then ` + dispatchFormSessionSQL(expr) + `
	end)`
}

// RoleClaimSQL is RoleClaim as an SQL expression over the subject expr, by contracts.RoleClaimOf's
// rule: the key, or null for another family, an empty name or one holding a wildcard. One token
// after the prefix is the role itself. Two tokens whose first is NoProject or a project key give
// the bare role when the first is NoProject or the role is a Legion role whose token is a project's
// (contracts.RoleProject), and <project>.<role> otherwise. Any other shape is the name after the
// prefix, as contracts.CanonicalRole reads it. The token is matched in lower case, since upper()
// follows the database's locale.
func RoleClaimSQL(expr string) string {
	name := afterPrefix(expr, contracts.RoleTopicPrefix)
	first, role := `split_part(`+name+`, '.', 1)`, `split_part(`+name+`, '.', 2)`
	legionRole := role + ` ~ '^legion-` + strings.ToLower(projectKey) + `-.'`
	return `(case
		when ` + inFamily(expr, contracts.RoleTopicPrefix) + ` then case
			when ` + name + ` = '' or strpos(` + name + `, '*') > 0 or strpos(` + name + `, '>') > 0 then null
			when strpos(` + name + `, '.') = 0 then ` + name + `
			when ` + name + ` ~ '^(` + contracts.NoProject + `|` + projectKey + `)\.[^.]+$'
			     and (` + first + ` = '` + contracts.NoProject + `' or ` + legionRole + `) then ` + role + `
			else ` + name + `
		end
	end)`
}
