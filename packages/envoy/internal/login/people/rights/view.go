// Package rights intersects verified session authority with Dispatch's applied access list.
// It knows no token encoding, clock, database or connection.
package rights

import (
	"errors"
	"slices"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/fold"
)

// Member is a person's kind as the sign-in classified it. Unknown is a session without a person, or a
// person's login from before kinds were kept: it counts as a full member's, which alone is no loss.
type Member string

const (
	MemberUnknown Member = ""
	MemberFull    Member = "full"
	MemberLimited Member = "limited"
)

const (
	ScopeNamed     = "named"
	ScopePerson    = "person"
	ScopePublic    = "public"
	ScopeConsented = "consented"
)

var (
	ErrNoList = errors.New("rights: no applied access list")
	ErrScope  = errors.New("rights: authority does not permit a session")
	ErrHeld   = errors.New("rights: the represented person is on hold")
	ErrRenew  = errors.New("rights: authority has changed; get a new token")
)

// Subject carries already verified authority. Person includes a person represented by a machine;
// Service identifies a personless session. SharedMachine restricts that session to public projects.
// Granted alone gives project rights. Omitted contains verified issuer omissions used only for
// request comparison. Member alone says who is a colleague: neither an address nor a granted key does.
// HoldPerson is somebody whose hold the session is judged by although it does not act for them, such as
// the person under whose session name a machine works. Their projects, kind and limits do not count.
type Subject struct {
	Person        string
	HoldPerson    string
	Service       string
	SharedMachine bool
	Scope         string
	ReadOnly      bool
	ApproveOnly   bool
	Member        Member
	Granted       []string
	Omitted       []string
}

// Requested returns the original request's normalized keys. It does not grant any of them.
func (s Subject) Requested() []string {
	keys := make([]string, 0, len(s.Granted)+len(s.Omitted))
	keys = append(keys, s.Granted...)
	keys = append(keys, s.Omitted...)
	slices.Sort(keys)
	return slices.Compact(keys)
}

// View is one applied list. The zero value establishes no authority.
type View struct {
	list     accesswire.List
	projects map[string]int
}

// New takes a verified list. Its slices must remain unchanged while the view is used.
func New(list accesswire.List) View {
	projects := make(map[string]int, len(list.Projects))
	for i := range list.Projects {
		if _, found := projects[list.Projects[i].Key]; !found {
			projects[list.Projects[i].Key] = i
		}
	}
	return View{list: list, projects: projects}
}

// Check refuses authority that the current list no longer permits. It cannot widen the token's
// operation or project restrictions, and its errors contain no identity or project key.
func (v View) Check(s Subject) error {
	if !s.session() {
		return ErrScope
	}
	if v.projects == nil {
		return ErrNoList
	}
	if v.held(s) {
		return ErrHeld
	}
	for _, key := range s.Granted {
		if !v.sees(s, key) {
			return ErrRenew
		}
	}
	return nil
}

// Judged is the authority as the list judges it: a person whom the list limits is limited, also while the
// kind that the sign-in was told still says full. Everybody else keeps that kind, since a person whom the
// list does not limit need not be a colleague.
func (v View) Judged(s Subject) Subject {
	if v.limited(s) {
		s.Member = MemberLimited
	}
	return s
}

// Dependent reports whether the authority ends with the contact to Dispatch: that of a limited person,
// and that over a project that is not public. A full member's sessions with public projects alone go
// on, and so do a service's.
func (v View) Dependent(s Subject) bool {
	if s.limited() || v.limited(s) {
		return true
	}
	return slices.ContainsFunc(s.Granted, func(key string) bool {
		index, found := v.projects[key]
		return !found || v.list.Projects[index].State != accesswire.Public
	})
}

func (s Subject) session() bool {
	if s.ReadOnly || s.ApproveOnly || s.Person == "" && s.Service == "" {
		return false
	}
	if s.Person == "" && len(s.Granted) > 0 && s.Scope != ScopeNamed && s.Scope != ScopePublic {
		return false
	}
	switch s.Member {
	case MemberUnknown, MemberFull, MemberLimited:
	default:
		return false
	}
	switch s.Scope {
	case ScopeNamed, ScopePublic, ScopePerson:
		return true
	case ScopeConsented:
		return s.Person != ""
	default:
		return false
	}
}

func (s Subject) limited() bool { return s.Person != "" && s.Member == MemberLimited }

func (v View) held(s Subject) bool {
	return slices.ContainsFunc([]string{s.Person, s.HoldPerson}, func(person string) bool {
		return person != "" && slices.Contains(v.list.OnHold, fold.ASCII(person))
	})
}

func (v View) limited(s Subject) bool {
	return s.Person != "" && slices.Contains(v.list.Limited, fold.ASCII(s.Person))
}

func (v View) sees(s Subject, key string) bool {
	index, found := v.projects[key]
	if !found {
		return false
	}
	project := &v.list.Projects[index]
	identity := s.Person
	if identity == "" {
		identity = s.Service
	}
	if !v.list.Sees(identity, key) {
		return false
	}
	if s.SharedMachine && project.State != accesswire.Public {
		return false
	}
	if s.limited() && project.State == accesswire.Public {
		return slices.Contains(project.Named, fold.ASCII(identity))
	}
	return true
}

// Loss identifies lost admitted authority, not permanent credential ends. A hold reaches
// every connection of the person, so it needs no separate project or membership cause.
type Loss struct {
	Hold       bool
	Membership bool
	Projects   []string
}

// Any reports whether anything is lost.
func (l Loss) Any() bool { return l.Hold || l.Membership || len(l.Projects) != 0 }

// Losses answers what of an admitted authority the list no longer permits, whatever an earlier list
// said. The zero view proves no loss.
func (v View) Losses(s Subject) Loss {
	if v.projects == nil {
		return Loss{}
	}
	if v.held(s) {
		return Loss{Hold: true}
	}
	loss := Loss{Membership: !s.limited() && v.limited(s)}
	for _, key := range s.Granted {
		if !v.sees(s, key) && !slices.Contains(loss.Projects, key) {
			loss.Projects = append(loss.Projects, key)
		}
	}
	slices.Sort(loss.Projects)
	return loss
}
