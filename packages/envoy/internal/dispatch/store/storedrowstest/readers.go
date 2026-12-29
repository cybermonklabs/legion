// Package storedrowstest stores the rows about GitHub repositories that a private and a public project use, one of each
// kind in each relation, and says which readers get each kind. It imports no package that imports store, so that the
// tests of store can use it too.
package storedrowstest

import "slices"

const (
	// Hidden is the private project and Open the public one.
	Hidden = "HUSH"
	Open   = "OPEN"
)

type Reader string

const (
	MemberOfHidden  Reader = "a member of HUSH"
	Outsider        Reader = "a full member outside HUSH"
	OutsidersAgent  Reader = "the agent of a full member outside HUSH"
	AgentWithHidden Reader = "an agent without a person that lists HUSH"
	AgentWithNone   Reader = "an agent without a person that lists no project"
	SharedToken     Reader = "the shared agent token"
	LimitedInOpen   Reader = "a limited member of OPEN"
	LimitedInHidden Reader = "a limited member of HUSH"
	NoViewer        Reader = "a connection without a viewer"
)

var Readers = []Reader{
	MemberOfHidden, Outsider, OutsidersAgent, AgentWithHidden, AgentWithNone, SharedToken, LimitedInOpen, LimitedInHidden, NoViewer,
}

// Sights holds one reader for each sight that the access rule gives. A reader of the same sight reads the same rows.
var Sights = []Reader{MemberOfHidden, Outsider, LimitedInOpen, LimitedInHidden, NoViewer}

// Sight is what the access rule gives a reader: the projects that it sees, whether those are all, and whether it is
// anyone but a limited member.
type Sight struct {
	Projects     []string
	EveryProject bool
	Open         bool
}

// SightOf answers what reader sees, and no sight for the connection without a viewer. public says that every project is.
func SightOf(reader Reader, public bool) (sight Sight, viewer bool) {
	switch reader {
	case NoViewer:
		return Sight{}, false
	case LimitedInOpen:
		return Sight{Projects: []string{Open}}, true
	case LimitedInHidden:
		return Sight{Projects: []string{Hidden}}, true
	case MemberOfHidden, AgentWithHidden:
		public = true
	}
	if public {
		return Sight{Projects: []string{Hidden, Open}, EveryProject: true, Open: true}, true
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
	NoPullRequest            Kind = "a row of no pull request"
	UnknownCommit            Kind = "a row of a commit that Dispatch knows nothing of"
	ShipsHidden              Kind = "a row of no pull request whose deploy shipped a pull request of HUSH"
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
	FormerHeadOfHidden       Kind = "a commit that was the head of a pull request of HUSH"
	FormerHeadOfBoth         Kind = "a commit that was the head of a pull request of each project"
	ListsBothHoldsHidden     Kind = "a list that holds a pull request of each project"
	ListsBothLeavesHiddenOut Kind = "a list that holds a pull request of OPEN and leaves one of HUSH out"
	NamesHiddenBeside        Kind = "an event of OPEN that names a pull request of HUSH beside what it is about"
	ListsUnstored            Kind = "a list that holds a pull request that Dispatch does not store"
)

var (
	seeBoth    = []Reader{MemberOfHidden, AgentWithHidden}
	notLimited = append(slices.Clone(seeBoth), Outsider, OutsidersAgent, AgentWithNone, SharedToken)
	ofOpen     = append(slices.Clone(notLimited), LimitedInOpen)
	ofHidden   = append(slices.Clone(seeBoth), LimitedInHidden)
)

// readersOf is which readers get each kind of row in a repository of each standing. A kind has no entry for a repository
// that cannot hold it: a pull request that an issue of HUSH links, or that names or cites one, makes HUSH name its
// repository, and a link or an attribution of OPEN names it too.
var readersOf = map[Kind]map[Standing][]Reader{
	NoPullRequest:            {Closed: seeBoth, Shared: notLimited, Opened: notLimited, Free: notLimited},
	UnknownCommit:            {Closed: seeBoth, Shared: seeBoth, Opened: notLimited, Free: notLimited},
	ShipsHidden:              {Shared: notLimited},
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
	FormerHeadOfHidden:       {Closed: ofHidden, Shared: ofHidden},
	FormerHeadOfBoth:         {Closed: seeBoth, Shared: seeBoth},
	ListsBothHoldsHidden:     {Closed: seeBoth, Shared: seeBoth},
	ListsBothLeavesHiddenOut: {Closed: seeBoth, Shared: seeBoth},
	NamesHiddenBeside:        {Shared: ofOpen},
	ListsUnstored:            {Closed: seeBoth, Shared: seeBoth, Opened: notLimited, Free: notLimited},
}

var (
	pullRequestKinds = []Kind{
		ClaimsHidden, ClaimsOpen, LinkedByOpen, ClaimsOpenLinkedByOpen, ClaimsOpenLinkedByHidden, BranchOpenBodyHidden, ClaimsHiddenElsewhere,
		ClaimsHiddenLinkedByOpen, CitesWhatBothLink, UnreadLinkedByOpen, Unread, Unclaimed, AttributedToHidden,
	}
	commitKinds = append(slices.Clone(pullRequestKinds), FormerHeadOfHidden, FormerHeadOfBoth, NoPullRequest)
	ciKinds     = append(slices.Clone(commitKinds), UnknownCommit)
	deployKinds = append(slices.Clone(commitKinds), ShipsHidden)
	listKinds   = append(slices.Clone(pullRequestKinds), ListsBothHoldsHidden, ListsUnstored, NoPullRequest)
	groupKinds  = append(slices.DeleteFunc(slices.Clone(listKinds), func(kind Kind) bool { return kind == ListsBothHoldsHidden || kind == NoPullRequest }), UnknownCommit)
	batchKinds  = append(slices.Clone(listKinds), ListsBothLeavesHiddenOut)
)

// Gets is whether reader gets the row of subject in place, a relation or one of EventPlaces. public says that no project
// is private: every reader but a limited member and the connection without a viewer then gets every row.
func (w *World) Gets(reader Reader, place string, subject *Subject, public bool) bool {
	sight, viewer := SightOf(reader, public)
	held := PlaceNamed(place)
	if !viewer || held.project != "" && !slices.Contains(sight.Projects, held.project) {
		return false
	}
	if held.everyProject {
		return sight.EveryProject
	}
	if held.listedAlone && subject.Kind == ListsBothLeavesHiddenOut {
		alone := *subject
		alone.Kind, subject = ClaimsOpen, &alone
	}
	return w.Reads(reader, subject, public)
}

// Reads is Gets where what is about subject stands on no project.
func (w *World) Reads(reader Reader, subject *Subject, public bool) bool {
	sight, _ := SightOf(reader, public)
	return public && sight.Open || slices.Contains(readersOf[subject.Kind][w.Repositories[subject.Repo]], reader)
}
