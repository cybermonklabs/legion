package store_test

// row_security_world_test.go is the generator of the row-security differential run
// (TestRowSecurityAnswersTheVisibilityRuleOnEveryReadPath, INFRA-7193 R1): access worlds of the
// shapes INFRA-3862's R2 names, the callers that read them, and the rule each caller is held to,
// written here apart from the policies' SQL and from the access package.

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// rsPerson is one person of a world: a full member, a limited member (member kind restricted), or
// a login no people row holds (kind ""), whom only a broker token names: the broker signs in only
// people of its sign-in domain, so such a person reads as a full member (access.VisibleProjectsSQL's
// $2, R2's "full member").
type rsPerson struct {
	login string
	kind  model.MemberKind
}

// rsGroup is one access group: its owner and its members.
type rsGroup struct {
	name, owner string
	members     []string
}

// rsProject is one project of a world: its key, whether it is private, its owner (a full member),
// the people and groups its access list names, and its default repository.
type rsProject struct {
	key     string
	private bool
	owner   string
	persons []string
	groups  []string
	repo    string
}

// rsCaller is one caller of a world, with the facts R2 decides it by: the person it acts for (""
// for a credential of no person), whether it is that person's browser, whose list covers every
// project, and its list of projects. actor is the caller as a request presents it, which the run
// resolves to a viewer through access.Resolve, as the API's viewer middleware does.
type rsCaller struct {
	name    string
	actor   model.Actor
	person  string
	browser bool
	lists   []string
}

// rsWorld is one generated access world: its people, groups, projects and callers, and the seed
// that made it.
type rsWorld struct {
	seed     uint64
	people   []rsPerson
	groups   []rsGroup
	projects []rsProject
	callers  []rsCaller
}

// rsProjectKeys are the keys a world's projects take, in order.
var rsProjectKeys = []string{"PA", "PB", "PC", "PD", "PE"}

// newRSWorld makes the world of seed: two to four full members, one to three limited members and
// one person of no people row; one or two groups of members of both kinds; three to five projects,
// each private with even odds unless the seed makes a world with no private project (one seed in
// four, R6's deployment), each owned by a full member and listing a random part of the people and
// groups; and the callers: each member's browser, personal token and broker token, the broker
// token of the person of no people row, and a token of no person, each token with a random list
// of the projects, empty included.
func newRSWorld(seed uint64) *rsWorld {
	random := rand.New(rand.NewPCG(seed, 0x7193))
	w := &rsWorld{seed: seed}
	full := 2 + random.IntN(3)
	limited := 1 + random.IntN(3)
	for i := range full {
		w.people = append(w.people, rsPerson{login: fmt.Sprintf("full%d@example.com", i+1), kind: model.MemberFull})
	}
	for i := range limited {
		w.people = append(w.people, rsPerson{login: fmt.Sprintf("limited%d@other.example", i+1), kind: model.MemberRestricted})
	}
	w.people = append(w.people, rsPerson{login: "newcomer@example.com", kind: model.MemberNone})
	members := w.memberLogins()
	fullLogins := w.loginsOf(model.MemberFull)
	for i := range 1 + random.IntN(2) {
		group := rsGroup{name: fmt.Sprintf("crew%d", i+1), owner: pick(random, fullLogins)}
		group.members = sample(random, members, 1+random.IntN(len(members)))
		w.groups = append(w.groups, group)
	}
	allPublic := seed%4 == 0
	for _, key := range rsProjectKeys[:3+random.IntN(3)] {
		project := rsProject{key: key, owner: pick(random, fullLogins), repo: "acme/" + strings.ToLower(key) + "-repo"}
		project.private = !allPublic && random.IntN(2) == 0
		project.persons = sample(random, members, random.IntN(len(members)+1))
		for _, group := range w.groups {
			if random.IntN(2) == 0 {
				project.groups = append(project.groups, group.name)
			}
		}
		w.projects = append(w.projects, project)
	}
	keys := w.projectKeys()
	list := func() []string { return sample(random, keys, random.IntN(len(keys)+1)) }
	tokens := 0
	for _, person := range w.people {
		if person.kind == model.MemberNone {
			continue
		}
		w.callers = append(w.callers, rsCaller{
			name:   person.login + "'s browser",
			actor:  model.Actor{Kind: "user", ID: person.login, Credential: &model.Credential{Scopes: model.Scopes}},
			person: person.login, browser: true,
		})
		tokens++
		personal := list()
		w.callers = append(w.callers, rsCaller{
			name: fmt.Sprintf("%s's personal token listing %v", person.login, personal),
			actor: model.Actor{Kind: "session", Owner: new(person.login),
				Credential: &model.Credential{Scopes: model.Scopes, TokenID: fmt.Sprintf("token-%d", tokens), Projects: personal}},
			person: person.login, lists: personal,
		})
	}
	for _, person := range w.people {
		brokered := list()
		session := fmt.Sprintf("ses_broker_%d", len(w.callers)+1)
		w.callers = append(w.callers, rsCaller{
			name: fmt.Sprintf("%s's broker token listing %v", person.login, brokered),
			actor: model.Actor{Kind: "session", ID: session, Owner: new(person.login),
				Credential: &model.Credential{Scopes: model.Scopes, Session: session, Projects: brokered}},
			person: person.login, lists: brokered,
		})
	}
	service := list()
	w.callers = append(w.callers, rsCaller{
		name:  fmt.Sprintf("a token of no person listing %v", service),
		actor: model.Actor{Service: new("system:serviceaccount:legion:worker"), Credential: &model.Credential{Projects: service}},
		lists: service,
	})
	return w
}

// memberLogins is every person of the world a people row holds.
func (w *rsWorld) memberLogins() []string {
	var logins []string
	for _, person := range w.people {
		if person.kind != model.MemberNone {
			logins = append(logins, person.login)
		}
	}
	return logins
}

// loginsOf is every person of the world of kind.
func (w *rsWorld) loginsOf(kind model.MemberKind) []string {
	var logins []string
	for _, person := range w.people {
		if person.kind == kind {
			logins = append(logins, person.login)
		}
	}
	return logins
}

// projectKeys is the key of each project of the world, in order.
func (w *rsWorld) projectKeys() []string {
	keys := make([]string, 0, len(w.projects))
	for _, project := range w.projects {
		keys = append(keys, project.key)
	}
	return keys
}

// project is the world's project key, or nil.
func (w *rsWorld) project(key string) *rsProject {
	for i := range w.projects {
		if w.projects[i].key == key {
			return &w.projects[i]
		}
	}
	return nil
}

// anyPrivate reports whether the world holds a private project.
func (w *rsWorld) anyPrivate() bool {
	return slices.ContainsFunc(w.projects, func(project rsProject) bool { return project.private })
}

// kindOf is the member kind of login: a broker token's person whom no people row holds reads as a
// full member, since the broker signs in only people of its sign-in domain.
func (w *rsWorld) kindOf(login string) model.MemberKind {
	for _, person := range w.people {
		if person.login == login {
			if person.kind == model.MemberNone {
				return model.MemberFull
			}
			return person.kind
		}
	}
	return model.MemberNone
}

// personSees is R2's person rule, written from the world's facts: a person sees project key when
// it owns it, when its access list names the person or a group the person is a member of, or
// when the project is public and the person is a full member.
func (w *rsWorld) personSees(login, key string) bool {
	project := w.project(key)
	if project == nil {
		return false
	}
	if project.owner == login || slices.Contains(project.persons, login) {
		return true
	}
	for _, group := range w.groups {
		if slices.Contains(project.groups, group.name) && slices.Contains(group.members, login) {
			return true
		}
	}
	return !project.private && w.kindOf(login) == model.MemberFull
}

// callerSees is R2's visibility rule (dispatch://INFRA-3862/spec, "Visibility rule"), written from
// the world's facts: a caller sees project key if and only if its person, if any, sees it, and the
// project is public or the caller's list names it; a browser's list covers every project, and a
// caller of no person passes the person check.
func (w *rsWorld) callerSees(caller rsCaller, key string) bool {
	project := w.project(key)
	if project == nil {
		return false
	}
	if caller.person != "" && !w.personSees(caller.person, key) {
		return false
	}
	return !project.private || caller.browser || slices.Contains(caller.lists, key)
}

// open is whether caller is open: not a limited member's. An open caller reads every row that
// belongs to no project, as every caller did before a project could be private (model.Viewer's
// Open, INFRA-3862 plan R5), and a limited member's reads none.
func (w *rsWorld) open(caller rsCaller) bool {
	return caller.person == "" || w.kindOf(caller.person) != model.MemberRestricted
}

// rsNoProject is the owner the generator records for a row that belongs to no project.
const rsNoProject = ""

// admits is the expected answer for one row: caller reads it when it reads every owner the
// generator recorded for it, a project by callerSees and rsNoProject by open.
func (w *rsWorld) admits(caller rsCaller, owners []string) bool {
	for _, owner := range owners {
		if owner == rsNoProject {
			if !w.open(caller) {
				return false
			}
			continue
		}
		if !w.callerSees(caller, owner) {
			return false
		}
	}
	return true
}

// describe is the world in one paragraph, which a failure prints so that it can be read again.
func (w *rsWorld) describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "world of seed %d:", w.seed)
	for _, person := range w.people {
		kind := string(person.kind)
		if kind == "" {
			kind = "no people row"
		}
		fmt.Fprintf(&b, " %s (%s);", person.login, kind)
	}
	for _, group := range w.groups {
		fmt.Fprintf(&b, " group %s of %v;", group.name, group.members)
	}
	for _, project := range w.projects {
		visibility := "public"
		if project.private {
			visibility = "private"
		}
		fmt.Fprintf(&b, " %s %s, owner %s, lists persons %v and groups %v;", project.key, visibility, project.owner, project.persons, project.groups)
	}
	return b.String()
}

// pick is one of values, chosen by random.
func pick(random *rand.Rand, values []string) string {
	return values[random.IntN(len(values))]
}

// sample is n of values, chosen by random, in values' order.
func sample(random *rand.Rand, values []string, n int) []string {
	chosen := random.Perm(len(values))[:n]
	slices.Sort(chosen)
	picked := make([]string, 0, n)
	for _, index := range chosen {
		picked = append(picked, values[index])
	}
	return picked
}
