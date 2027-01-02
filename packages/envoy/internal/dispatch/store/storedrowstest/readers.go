// Package storedrowstest stores the pull requests of GitHub repositories that a private and a public project use, one of each
// kind in each repository, and says which readers get each kind. It imports no package that imports store, so that the
// tests of store can use it.
package storedrowstest

import "slices"

const (
	// Hidden is the private project and Open the public one.
	Hidden = "HUSH"
	Open   = "OPEN"
)

// Reader is one reader of each sight that the access rule gives. A reader of the same sight reads the same rows.
type Reader string

const (
	MemberOfHidden  Reader = "a member of HUSH"
	Outsider        Reader = "a full member outside HUSH"
	LimitedInOpen   Reader = "a limited member of OPEN"
	LimitedInHidden Reader = "a limited member of HUSH"
	NoViewer        Reader = "a connection without a viewer"
)

var Readers = []Reader{MemberOfHidden, Outsider, LimitedInOpen, LimitedInHidden, NoViewer}

// Sight is what the access rule gives a reader: the projects that it sees, and whether it is anyone but a limited member.
type Sight struct {
	Projects []string
	Open     bool
}

// SightOf answers what reader sees, and no sight for the connection without a viewer. public says that every project is.
func SightOf(reader Reader, public bool) (sight Sight, viewer bool) {
	switch {
	case reader == NoViewer:
		return Sight{}, false
	case reader == LimitedInOpen:
		return Sight{Projects: []string{Open}}, true
	case reader == LimitedInHidden:
		return Sight{Projects: []string{Hidden}}, true
	case reader == MemberOfHidden || public:
		return Sight{Projects: []string{Hidden, Open}, Open: true}, true
	}
	return Sight{Projects: []string{Open}, Open: true}, true
}

// Standing is what the projects make of a repository.
type Standing string

const (
	Closed Standing = "only HUSH opens it"
	Shared Standing = "both projects open it"
	Opened Standing = "only OPEN opens it, and HUSH does not name it"
	Free   Standing = "no project names it"
)

// Kind is what a row is about.
type Kind string

const (
	ClaimsHidden             Kind = "a pull request that claims an issue of HUSH"
	ClaimsOpen               Kind = "a pull request that claims an issue of OPEN"
	LinkedByOpen             Kind = "a pull request that only a link of OPEN names"
	ClaimsOpenLinkedByOpen   Kind = "a pull request that claims an issue of OPEN and that OPEN links"
	ClaimsOpenLinkedByHidden Kind = "a pull request that claims an issue of OPEN and that HUSH links by its files page"
	BranchOpenBodyHidden     Kind = "a pull request whose branch names an issue of OPEN and whose body names one of HUSH"
	ClaimsHiddenElsewhere    Kind = "a pull request whose words name only an issue of HUSH in another repository"
	ClaimsHiddenLinkedByOpen Kind = "a pull request whose words claim an issue of HUSH and that a link gives to OPEN"
	CitesWhatBothLink        Kind = "a pull request that cites a GitHub issue which both projects link"
	UnreadLinkedByOpen       Kind = "a pull request with unread words that OPEN links"
	Unread                   Kind = "a pull request with unread words that nobody links"
	Unclaimed                Kind = "a pull request that names no issue and that nobody links"
	AttributedToHidden       Kind = "a pull request that names no issue and that its stored attribution gives to HUSH"
	LentByHidden             Kind = "a pull request of OPEN that one of HUSH lends its rank"
)

var (
	seeBoth    = []Reader{MemberOfHidden}
	notLimited = []Reader{MemberOfHidden, Outsider}
	ofOpen     = []Reader{MemberOfHidden, Outsider, LimitedInOpen}
	ofHidden   = []Reader{MemberOfHidden, LimitedInHidden}
)

var readersOf = map[Kind]map[Standing][]Reader{
	ClaimsHidden:             {Closed: ofHidden, Shared: ofHidden},
	ClaimsOpen:               {Closed: ofOpen, Shared: ofOpen, Opened: ofOpen},
	LinkedByOpen:             {Closed: seeBoth, Shared: notLimited, Opened: notLimited},
	ClaimsOpenLinkedByOpen:   {Closed: ofOpen, Shared: ofOpen, Opened: ofOpen},
	ClaimsOpenLinkedByHidden: {Closed: seeBoth, Shared: seeBoth},
	BranchOpenBodyHidden:     {Closed: seeBoth, Shared: seeBoth},
	ClaimsHiddenElsewhere:    {Closed: ofHidden, Shared: ofHidden},
	ClaimsHiddenLinkedByOpen: {Closed: seeBoth, Shared: seeBoth},
	CitesWhatBothLink:        {Closed: seeBoth, Shared: seeBoth},
	UnreadLinkedByOpen:       {Closed: seeBoth, Shared: seeBoth, Opened: seeBoth},
	Unread:                   {Closed: seeBoth, Shared: seeBoth, Opened: notLimited, Free: notLimited},
	Unclaimed:                {Closed: seeBoth, Shared: notLimited, Opened: notLimited, Free: notLimited},
	AttributedToHidden:       {Closed: seeBoth},
	LentByHidden:             {Shared: seeBoth},
}

var pullRequestKinds = []Kind{
	ClaimsHidden, ClaimsOpen, LinkedByOpen, ClaimsOpenLinkedByOpen, ClaimsOpenLinkedByHidden, BranchOpenBodyHidden, ClaimsHiddenElsewhere,
	ClaimsHiddenLinkedByOpen, CitesWhatBothLink, UnreadLinkedByOpen, Unread, Unclaimed,
}

// Reads is whether reader gets a row of subject. public says that no project is private: every reader but a limited member
// and the connection without a viewer then gets every row.
func (w *World) Reads(reader Reader, subject *Subject, public bool) bool {
	sight, _ := SightOf(reader, public)
	return public && sight.Open || slices.Contains(readersOf[subject.Kind][w.standings[subject.Repo]], reader)
}
