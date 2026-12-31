// Package visible judges whether a session may see a copy of a message now, and what has to be cut out
// of the text first. The listener asks it before it relays a copy to a session that the rule for private
// projects limits.
//
// Every fact comes in as a value: the package reads no store and no clock. A fact that its caller could
// not read has a value of its own, and the answer is then NotNow wherever that fact decides. It is never
// taken for a yes, and never for "nothing there". Only a member that the rights do not state needs no
// such value: it counts as a limited one.
//
// What a topic of a list means is not judged here.
package visible

import (
	"bytes"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Answer says what may happen with a copy.
type Answer uint8

const (
	// NotNow means that the copy cannot be judged yet. It waits, and so does what comes after it for
	// this session.
	NotNow Answer = iota
	// Whole means that the text goes out as it is stored.
	Whole
	// Cut means that the text goes out without what the session may not see in it: what it says of
	// projects, agents and other sessions, and what an event holds for the servers alone.
	Cut
	// Withheld means that the session may not see the copy.
	Withheld
	// AnotherSession means an instruction of the daemon to a session that this one replaced. It was for
	// that session alone, so unlike a withheld copy it leaves no trace with this one.
	AnotherSession
)

// Verdict is the answer for one copy and one session.
type Verdict struct {
	Answer Answer
	// Data is the text to give out with Whole and Cut.
	//
	// With NotNow it is nil, but for a text that quotes a reply of a project that nobody can tell now.
	// Then it is the text without the quote. The listener gives that out where the list of private
	// projects is whole and only the rights are unread. A caller that stores a copy, or hands it out only
	// once, waits instead, since it would lose the quote for good.
	Data []byte
	// Err says why the text cannot be placed in a project, or why nothing can be cut out of it. It is a
	// *frameprojects.Failure where the code that cuts failed, which the caller logs. A notice that an event
	// reached no session has frameprojects.ErrDispatchProjectUnread where the session may not see each
	// project of that event. Err is nil where the rights do not allow the copy itself.
	//
	// With NotNow it means that the copy goes out only if it turns out that nothing has to be cut. The
	// listener drops the copy for it. A caller that stores a copy waits, as with every NotNow.
	Err error
}

// Member says which projects the person behind a session sees.
type Member uint8

const (
	// LimitedMember sees only the projects that name them, public ones too. Their session gets the
	// messages of those projects, its own mail and that of its roles, and nothing else. An event of a
	// Slack channel, a team or a meeting counts as theirs where Copy.Projects holds one of those
	// projects. An event of GitHub's never does: it can show what GitHub does not show them. Rights that
	// do not say which member it is count as a limited one's, so this is the zero value.
	LimitedMember Member = iota
	// FullMember sees every public project. A service counts as one.
	FullMember
)

// Reader is the session that a copy is for, with its rights of this moment.
type Reader struct {
	Session string
	// Addressed holds the sessions whose direct mail comes to this one. No session can follow the direct name of another,
	// so a host's word for a name is enough: a copy for that session lies here only since it was replaced.
	Addressed []string
	// Replaced holds the sessions of which an event shows this one what it shows them. A host's word is no proof for that.
	Replaced []string
	// Projects are the projects that the rights name. They count only where RightsKnown is true.
	Projects    []string
	RightsKnown bool
	Member      Member
	// ScopeOpensMail is false for rights that open no mail at all. ReaderOf reads it from stated rights.
	ScopeOpensMail bool
}

// ReaderOf returns the reader that stated rights make. They open mail where they open a role send, and
// no scope word opens a private project: only the projects of the rights do.
//
// The member is the word of the sign-in, and a LimitedMember where the rights have no such word.
func ReaderOf(session string, rights native.CanonicalScope, member Member) Reader {
	return Reader{
		Session: session, Projects: rights.Projects, RightsKnown: true, Member: member,
		ScopeOpensMail: rights.MaySend(),
	}
}

// ListState says how much of the list of private projects its reader has.
type ListState uint8

const (
	// ListUnread means that no reading is young enough to count. The session's own projects still count.
	ListUnread ListState = iota
	// ListPartial means that the list answers but does not count as whole: its key synced is missing, or
	// the stored header of synced or of a delete does not show that Dispatch wrote it. The first is the
	// sign of a new or a restored store and the second of an older Dispatch, so no copy that speaks of a
	// project goes out, not even of the session's own.
	ListPartial
	// ListWhole means that each project outside the list is public.
	ListWhole
)

// PrivateList is the list of private projects. Its projects count only where State is ListWhole.
type PrivateList struct {
	State    ListState
	Projects []string
}

// Copy is a message as it is stored for a session.
type Copy struct {
	Subject string
	// Origin is the first subject of the message, as bus.KeepOf reads it from the headers. On a subject
	// where a sender could name another one, it is Subject.
	Origin string
	// OriginUnknown is true for a message that was handed over and whose first subject nobody can tell.
	// Origin is then Subject. Only a session that may see every project gets such a copy.
	OriginUnknown bool
	Text          frameprojects.Text
	// Projects are those that the message belongs to and that neither its subjects nor its text show:
	// the projects that name a Slack channel, a team or a meeting, public ones too, and the project of an
	// event whose text was too large to keep, so that a word stands in its place.
	Projects []string
	// ProjectsKnown is true where the caller could tell those projects, also where there are none. Where
	// it is false the copy waits, unless no such project could change the answer.
	ProjectsKnown bool
	// TopicClosed is true where the deployment does not let this program follow the copy's topic.
	TopicClosed bool
}

// Judge says whether reader may see copied now.
//
// A message to a session's own subject is not of the project that the subject names: that is the one the
// session works for. The merge state of a pull request counts as GitHub's, though it comes on a lane of
// the session's own.
//
// Of the projects that name a channel, a team or a meeting, one of a limited member's own is enough. The
// others may be public, but a private one that the rights do not name still withholds the event.
//
// An instruction of the daemon is told by the copy's subjects alone, since any sender can write its topic
// into a text.
//
// The text that a verdict holds is ready for the session. Nothing in it is for the servers alone, so a
// caller that hands it out has no step left.
func Judge(reader Reader, private PrivateList, copied Copy) Verdict {
	if copied.isInputTo(reader.Addressed) {
		return Verdict{Answer: AnotherSession}
	}
	if copied.TopicClosed {
		return Verdict{Answer: Withheld}
	}
	text := copied.TextFor(reader)
	named, err := copied.projectsOf(text)
	ofNone := err == nil && len(named)+len(copied.Projects) == 0
	worst := reader.seesProjectsOf(copied, private)
	if reader.Member != FullMember && (copied.isOf(contracts.GithubEvents) || ofNone && copied.ProjectsKnown && !reader.isAddressedBy(copied.Subject)) {
		worst = max(worst, reader.seesBeyondRights())
	}
	if !copied.ProjectsKnown {
		worst = max(worst, min(unread, reader.seesEvery(private)))
	}
	if copied.OriginUnknown {
		worst = max(worst, reader.seesEvery(private))
	}
	var event *eventFacts
	if text.Event != nil {
		event = &eventFacts{owner: text.Owner, undelivered: text.UndeliveredProjects(), cut: func(by frameprojects.Reader) ([]byte, bool, error) {
			shown, err := text.Cut(by)
			return shown, !bytes.Equal(shown, text.Data), err
		}}
	}
	verdict := judge(reader, private, worst, named, err, event)
	if verdict.Answer == Whole {
		verdict.Data = text.Data
	}
	if verdict.Data == nil {
		return verdict
	}
	shown, err := frameprojects.WithoutListenerFields(verdict.Data)
	if err != nil {
		return Verdict{Answer: Withheld, Err: err}
	}
	if verdict.Answer == Whole && !bytes.Equal(shown, verdict.Data) {
		verdict.Answer = Cut
	}
	verdict.Data = shown
	return verdict
}

// RecordedFacts is what a caller kept of a copy whose text it no longer has.
//
// Projects are those of the copy's subjects and text, and ProjectErr says why they could not be read.
// MentionedProjects are the other projects that the text speaks of. MentionErr is an error found while
// reading mentions with every project visible, not one found only when hiding a mention.
//
// The other fields hold what a Dispatch event asks of its reader beside that. Unplaced is true where the
// event names another session, or an item or a quote whose project it does not tell. Results are the
// projects that the results of a check were recorded in, and ResultErr says why the event cannot be shown
// without one of them. Undelivered are the projects of the event that a notice says reached no session. In
// both lists a project that the event does not tell stands as "", and the event's own project is left out.
type RecordedFacts struct {
	Projects          []string
	ProjectErr        error
	MentionedProjects []string
	MentionErr        error
	Unplaced          bool
	Results           []string
	ResultErr         error
	Undelivered       []string
}

// JudgeRecorded judges the facts that a caller kept, without the copy's text or subject-only rules.
//
// The record does not say whether a mention that has to be hidden can be cut out, so it counts as one that can.
// A record that names projects is judged by them alone, also where the event is GitHub's.
// An event of no project, as a person's direct message is, is judged by its mentions and by what it asks.
// A record without any of these facts is Whole even for a limited member where Judge withholds a GitHub or
// Slack event.
func JudgeRecorded(reader Reader, private PrivateList, facts RecordedFacts) (Answer, error) {
	verdict := judge(reader, private, seen, facts.Projects, facts.ProjectErr, &eventFacts{undelivered: facts.Undelivered, cut: func(by frameprojects.Reader) ([]byte, bool, error) {
		mentionHidden, resultHidden := false, false
		for _, project := range facts.MentionedProjects {
			mentionHidden = !by.Sees(project) || mentionHidden
		}
		for _, project := range facts.Results {
			resultHidden = !by.SeesResult(project) || resultHidden
		}
		unplacedHidden := facts.Unplaced && !by.SeesUnplaced()
		err := facts.MentionErr
		if err == nil && resultHidden {
			err = facts.ResultErr
		}
		return nil, mentionHidden || resultHidden || unplacedHidden, err
	}})
	return verdict.Answer, verdict.Err
}

type eventFacts struct {
	owner       string
	undelivered []string
	cut         func(by frameprojects.Reader) (shown []byte, hides bool, err error)
}

func judge(reader Reader, private PrivateList, worst sight, named []string, readErr error, event *eventFacts) Verdict {
	if !reader.ScopeOpensMail {
		return Verdict{Answer: Withheld}
	}
	switch max(worst, reader.projectSight(private, named, readErr)) {
	case hidden:
		return Verdict{Answer: Withheld, Err: readErr}
	case unread:
		return Verdict{Answer: NotNow}
	}
	if readErr != nil || event == nil || private.State == ListWhole && len(private.Projects) == 0 && reader.Member == FullMember {
		return Verdict{Answer: Whole}
	}
	for _, project := range event.undelivered {
		switch reader.seesResult(project, event.owner, private) {
		case hidden:
			return Verdict{Answer: Withheld, Err: frameprojects.ErrDispatchProjectUnread}
		case unread:
			return Verdict{Answer: NotNow}
		}
	}
	waits, quoteWaits := false, false
	shown, hides, err := event.cut(frameprojects.Reader{
		Session: reader.Session, Replaced: reader.Replaced,
		Sees:             func(project string) bool { return reader.seesMentioned(project, private).now(&waits) },
		SeesResult:       func(project string) bool { return reader.seesResult(project, event.owner, private).now(&waits) },
		SeesUnplaced:     func() bool { return reader.seesUnplaced(private).now(&waits) },
		SeesUnknownQuote: func() bool { return reader.seesEvery(private).now(&quoteWaits) },
	})
	mayGoOutWhole := waits || quoteWaits || reader.Member == FullMember && private.State != ListWhole
	switch {
	case err != nil && mayGoOutWhole:
		return Verdict{Answer: NotNow, Err: err}
	case err != nil:
		return Verdict{Answer: Withheld, Err: err}
	case waits:
		return Verdict{Answer: NotNow}
	case quoteWaits:
		return Verdict{Answer: NotNow, Data: shown}
	case hides:
		return Verdict{Answer: Cut, Data: shown}
	}
	return Verdict{Answer: Whole}
}

func (r Reader) projectSight(private PrivateList, named []string, readErr error) sight {
	worst := seen
	for _, project := range named {
		worst = max(worst, r.sees(project, private))
	}
	if readErr != nil {
		worst = max(worst, r.seesEvery(private))
	}
	return worst
}

type sight uint8

const (
	seen sight = iota
	unread
	hidden
)

func (s sight) now(waits *bool) bool {
	*waits = *waits || s == unread
	return s == seen
}

func (r Reader) sees(project string, private PrivateList) sight {
	return r.seesWhere(project, private, r.seesBeyondRights())
}

func (r Reader) seesMentioned(project string, private PrivateList) sight {
	if project == "" {
		return hidden
	}
	return r.sees(project, private)
}

func (r Reader) seesResult(project, owner string, private PrivateList) sight {
	switch {
	case project != "" && (project == owner || r.names(project)):
		return seen
	case !r.RightsKnown:
		return unread
	}
	return r.seesUnplaced(private)
}

func (r Reader) seesUnplaced(private PrivateList) sight {
	if r.Member == FullMember && private.State != ListWhole {
		return unread
	}
	return hidden
}

func (r Reader) seesWhere(project string, private PrivateList, public sight) sight {
	named := r.names(project)
	switch {
	case !named && public == hidden:
		return hidden
	case private.State == ListPartial:
		return unread
	case named:
		return seen
	case private.State != ListWhole:
		return unread
	case !slices.Contains(private.Projects, project):
		return public
	case r.RightsKnown:
		return hidden
	}
	return unread
}

func (r Reader) names(project string) bool {
	return r.RightsKnown && slices.Contains(r.Projects, project)
}

func (r Reader) seesBeyondRights() sight {
	if r.Member == FullMember {
		return seen
	}
	if r.RightsKnown {
		return hidden
	}
	return unread
}

func (r Reader) seesEvery(private PrivateList) sight {
	worst := r.seesBeyondRights()
	if private.State != ListWhole {
		return max(worst, unread)
	}
	for _, project := range private.Projects {
		worst = max(worst, r.sees(project, private))
	}
	return worst
}

func (r Reader) seesProjectsOf(copied Copy, private PrivateList) sight {
	worst, public := seen, r.seesBeyondRights()
	if copied.isOf(contracts.ChannelEvents) {
		if copied.ProjectsKnown && !slices.ContainsFunc(copied.Projects, r.names) {
			worst = public
		}
		public = seen
	}
	for _, project := range copied.Projects {
		worst = max(worst, r.seesWhere(project, private, public))
	}
	return worst
}

func (c Copy) isOf(kind contracts.EventFamily) bool {
	source := kind == contracts.GithubEvents && c.Text.Source == "github" ||
		kind == contracts.ChannelEvents && (c.Text.Source == "slack" || c.Text.Source == "ghostwispr")
	return source || contracts.VisibilityEventFamily(c.Subject) == kind ||
		contracts.VisibilityEventFamily(c.Origin) == kind || contracts.VisibilityEventFamily(c.Text.Topic) == kind
}

func (c Copy) isInputTo(sessions []string) bool {
	if len(sessions) == 0 {
		return false
	}
	return slices.ContainsFunc([]string{c.Subject, c.Origin}, func(subject string) bool {
		input := native.ParseAgentInputSubject(subject)
		return input.Class == native.AgentInputInFamily && slices.Contains(sessions, input.Input.Session)
	})
}

// Addressee returns the session that a message on subject is for: the one that an agent subject or a
// per-session form names, and for the topic of a subagent the session that the subagent belongs to. It is
// empty for every other subject, also for that of an instruction of the daemon.
func Addressee(subject string) string {
	if owner, ofSubagent := contracts.TaskSubagentTopicOwner(subject); ofSubagent {
		return owner
	}
	return contracts.SubjectSession(subject)
}

func (r Reader) isAddressedBy(subject string) bool {
	return r.Is(Addressee(subject)) || strings.HasPrefix(subject, contracts.RoleTopicPrefix)
}

// Is reports whether mail to session is mail to r.
func (r Reader) Is(session string) bool {
	return session != "" && (session == r.Session || slices.Contains(r.Addressed, session))
}
