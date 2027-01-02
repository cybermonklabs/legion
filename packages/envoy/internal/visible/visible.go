// Package visible judges whether a session may see a copy of a message now, and what has to be cut out
// of the text first. The listener asks it before it relays a copy to a session that the rule for private
// projects limits, and the role service before it gives a holder a page of its messages.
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
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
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
	// Data is the text to give out with Whole and Cut. It is nil with every other answer.
	Data []byte
	// SourceProjects are the projects that Data speaks of and does not name, and none where one of them is not
	// known. A caller that stores Data keeps them beside it for Copy.SourceProjects.
	SourceProjects []string
	// Err says why the text cannot be placed in a project, or why nothing can be cut out of it. It is a
	// *frameprojects.Failure where the code that cuts failed, which the caller logs. A notice that an event
	// reached no session has frameprojects.ErrDispatchProjectUnread where the session may not see each
	// project of that event. A frame that copyrules.ReadStoredFrame did not admit has its Refusal. Err is nil
	// where the rights do not allow the copy itself.
	//
	// With NotNow it means that the copy goes out only if it turns out that nothing has to be cut. The
	// listener drops the copy for it. A caller that stores a copy waits, as with every NotNow.
	Err error
}

// Refusal is a refusal of internal/copyrules, or the word that a record kept for one, as an error.
type Refusal string

func (r Refusal) Error() string { return string(r) }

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
	// TokenProjects are the projects that the session's token names, also those whose messages it gets no
	// more. CheckTooOld means that the rights are not known because their last check is too old, and
	// NoToken that the session has no token. All three count only for the results of a check and for the
	// projects of an event that reached no session, and only where such a project is public. ReaderOf sets
	// none of them. The role service sets TokenProjects to the projects of the copy's record, once it has
	// judged that the reader may see each of them.
	TokenProjects        []string
	CheckTooOld, NoToken bool
	// AwaitingCheck are the projects that the last check of the rights does not settle: it came too soon after
	// they turned private, or they can have turned private since the list was last read. They are not in
	// Projects, and a copy that needs one waits, whatever the list of private projects says. ReaderOf sets none.
	AwaitingCheck []string

	daemon bool
}

// ReaderOf returns the reader that stated rights make. They open mail where they open a role send, and
// no scope word opens a private project: only the projects of the rights do.
//
// Only the word full in the rights makes a FullMember. Another word, or none, makes a LimitedMember.
func ReaderOf(session string, rights native.CanonicalScope) Reader {
	reader := Reader{
		Session: session, Projects: rights.Projects, RightsKnown: true,
		ScopeOpensMail: rights.MaySend(),
	}
	if rights.Member == native.TokenMemberFull {
		reader.Member = FullMember
	}
	return reader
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
	// ListAbsent means that no list was ever written. No project counts as private then, but a message of
	// Slack waits, since a channel of a private project cannot be told from another.
	ListAbsent
	// ListWhole means that each project outside the list is public.
	ListWhole
)

// PrivateList is the list of private projects. Its projects count only where State is ListWhole.
type PrivateList struct {
	State    ListState
	Projects []string
}

func (p PrivateList) read() (projects []string, known bool) {
	if p.State == ListWhole {
		return p.Projects, true
	}
	return nil, p.State == ListAbsent
}

func (p PrivateList) sightOf(origin OriginFamily) sight {
	if origin != OtherOrigin && p.State != ListWhole {
		return unread
	}
	return seen
}

// OriginFamily is the word that a record of a message keeps for where the message came from.
type OriginFamily string

const (
	// SlackOrigin is a message of Slack, or one whose topic cannot be read. It waits until the list of
	// private projects is whole.
	SlackOrigin OriginFamily = "slack"
	// OtherOrigin is every other message. A record without a word waits as one of Slack does.
	OtherOrigin OriginFamily = "other"
)

// Copy is a message as it is stored for a session. CopyOf makes it, and one made without CopyOf is withheld.
type Copy struct {
	frame  copyrules.StoredFrame
	origin string
	text   frameprojects.Text
	// OriginUnknown is true for a message that was handed over and whose first subject nobody can tell.
	// Its origin is then the frame's own subject. Only a session that may see every project gets it.
	OriginUnknown bool
	// Projects are those that the message belongs to and that neither its subjects nor its text show:
	// the projects that name a Slack channel, a team or a meeting, public ones too, and the project of an
	// event whose text was too large to keep, so that a word stands in its place.
	Projects []string
	// Login is what the message asks of the reader's login, as CopyOf reads it from the text. A caller
	// whose text came without the list of protecting projects sets it, and adds the list's other
	// projects to Projects.
	Login native.LoginEntry
	// TooLarge is true where the text was too large to keep, so that a word stands in its place. Of a
	// private name only the family is compared then, so the caller compares the event with it before.
	TooLarge bool
	// ProjectsKnown is true where the caller could tell those projects, also where there are none. Where
	// it is false the copy waits, unless no such project could change the answer.
	ProjectsKnown bool
	// TopicClosed is true where the deployment does not let this program follow the copy's topic.
	TopicClosed bool
	// SourceProjects are Verdict.SourceProjects of a text that a caller stored after an earlier verdict.
	SourceProjects []string
}

// CopyOf returns the copy that an admitted frame is. A frame that was not admitted makes a copy that is
// withheld from every session.
//
// The origin is the first subject of the message. The listener reads it with bus.KeepOf, which gives the
// frame's own subject where a sender could name another one. The read service reads it from the header
// Envoy-First-Subject of the copy in the mailbox.
func CopyOf(frame copyrules.StoredFrame, origin string) Copy {
	text := frame.Text()
	return Copy{frame: frame, origin: origin, text: text, Login: text.Login}
}

// Text returns the one reading of the copy's text.
func (c Copy) Text() frameprojects.Text { return c.text }

// OriginFamily returns SlackOrigin for a copy whose origin or whose topic is one of Slack's. The topic
// counts because a copy can be stored without its origin (bus.OriginNamesMore), and one that cannot be
// read counts as Slack's.
func (c Copy) OriginFamily() OriginFamily {
	if c.text.TopicErr != nil || contracts.VisibilityEventFamily(c.origin) == contracts.SlackEvents || contracts.VisibilityEventFamily(c.text.Topic) == contracts.SlackEvents {
		return SlackOrigin
	}
	return OtherOrigin
}

func (c Copy) refusal() error {
	if refusal := c.frame.Refusal(); refusal != "" {
		return Refusal(refusal)
	}
	return nil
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
// A message of Slack waits until the list of private projects is whole, also where the rights name every
// project that is known to be private, and for a session without a token.
//
// An instruction of the daemon is told by the copy's subjects alone, since any sender can write its topic
// into a text.
//
// A limited member gets nothing of a message's sender but the id, also from an agent of their own project. The
// sender's title, folder, machine and roles can name what such a reader sees nowhere else.
//
// A copy whose name is private belongs to the project of that name (Copy.PrivateName). Its other projects
// and what its text speaks of are judged as in a copy with a public name.
//
// What a message asks of its reader's login (Copy.Login) is judged by the projects that the rights name, and
// by nothing else. A full member needs the name as a limited one does, and so does a reader who may see every
// project, also while no project is private. A message that no login may have is withheld at once, also while
// the rights are not known.
//
// The text that a verdict holds is ready for the session. Nothing in it is for the servers alone, so a
// caller that hands it out has no step left.
func Judge(reader Reader, private PrivateList, copied Copy) Verdict {
	return judgeCopy(reader, private, copied, private.sightOf(copied.OriginFamily()))
}

// JudgeWake says whether reader may be woken for copied now. It has the answer and the error of Judge, but
// a message of Slack does not wait for the list of private projects: a wake holds none of the text, and the
// copy is judged again before the session gets it. An error with NotNow means what Verdict.Err says.
func JudgeWake(reader Reader, private PrivateList, copied Copy) (Answer, error) {
	verdict := judgeCopy(reader, private, copied, seen)
	return verdict.Answer, verdict.Err
}

// JudgeHandOff says whether a Legion daemon may get copied now, a message to session, in that session's
// place. The daemon gets the text as it is stored, so the answer is never Cut: a copy that holds anything
// of a private project is Withheld. The daemon's login names no project, so a copy that asks for the name
// of one is Withheld too.
//
// The daemon sees every public project. What a cut hides from every session but one, such as the other
// session that a comment names, keeps nothing from it. Neither does what an event holds for the servers
// alone, nor a result of a check that does not say which project recorded it. A message of Slack waits as
// for a session. An error means what Verdict.Err says.
func JudgeHandOff(session string, private PrivateList, copied Copy) (Answer, error) {
	daemon := Reader{Session: session, RightsKnown: true, Member: FullMember, ScopeOpensMail: true, NoToken: true, daemon: true}
	verdict := judgeStored(daemon, private, copied, private.sightOf(copied.OriginFamily()))
	if verdict.Answer == Cut {
		return Withheld, nil
	}
	return verdict.Answer, verdict.Err
}

func judgeCopy(reader Reader, private PrivateList, copied Copy, origin sight) Verdict {
	verdict := judgeStored(reader, private, copied, origin)
	if verdict.Data == nil {
		return verdict
	}
	shown, sources, err := frameprojects.WithoutListenerFields(verdict.Data)
	if err != nil {
		return Verdict{Answer: Withheld, Err: err}
	}
	if reader.Member != FullMember {
		if shown, err = copyrules.SenderByIDAlone(shown); err != nil {
			return Verdict{Answer: Withheld, Err: err}
		}
	}
	if verdict.Answer == Whole && !bytes.Equal(shown, verdict.Data) {
		verdict.Answer = Cut
	}
	verdict.Data, verdict.SourceProjects = shown, sources
	return verdict
}

func judgeStored(reader Reader, private PrivateList, copied Copy, origin sight) Verdict {
	if err := copied.refusal(); err != nil {
		return Verdict{Answer: Withheld, Err: err}
	}
	name, text := copied.PrivateName()
	if name != nil && name.Err != nil {
		return Verdict{Answer: Withheld, Err: name.Err}
	}
	if copied.isInputTo(reader.Addressed) {
		return Verdict{Answer: AnotherSession}
	}
	if copied.TopicClosed {
		return Verdict{Answer: Withheld}
	}
	if name == nil {
		text = copied.publicTextFor(reader)
	}
	named, err := copied.projectsOf(text)
	ofNone := err == nil && len(named)+len(copied.Projects) == 0
	worst := max(origin, reader.seesProjectsOf(copied, private), reader.seesLogin(copied.Login))
	if name != nil {
		worst = max(worst, reader.seesPrivate(name.Project, private))
	}
	if reader.Member != FullMember && (copied.isOf(contracts.GithubEvents) || ofNone && copied.ProjectsKnown && !reader.IsAddressedBy(copied.frame.Subject())) {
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
		text.SourceProjects = copied.SourceProjects
		event = &eventFacts{owner: text.Owner, undelivered: text.UndeliveredProjects(frameprojects.Reader{Session: reader.Session, Replaced: reader.Replaced}), cut: func(by frameprojects.Reader) ([]byte, bool, error) {
			shown, err := copyrules.Cut(text, by)
			if shown == nil {
				return text.Data, false, err
			}
			return shown, true, err
		}}
	}
	verdict := judge(reader, private, worst, named, err, event)
	if verdict.Answer == Whole {
		verdict.Data = text.Data
	}
	return verdict
}

// RecordedFacts is what a caller kept of a copy whose text it no longer has.
//
// Private is what Copy.PrivateName returned, and nil for a copy without a private name.
//
// Projects are those of the copy's subjects and text, with those that protect the item of a Dispatch event
// (frameprojects.Text.Protected), and ProjectErr says why they could not be read. A
// refusal of copyrules.ReadStoredFrame counts there as any other error, so a full member's record is Whole
// for it where no project is private. Judge withholds such a message always, so a caller keeps no record of one.
// The record of a message with frameprojects.ErrProtectedProjectsUnread is Withheld from everybody, as the message is.
// Login is that of the copy (Copy.Login). A record without it is one of a message that asks nothing of a login.
// MentionedProjects are the other projects that the text speaks of. MentionErr is an error found while
// reading mentions with every project visible, not one found only when hiding a mention.
//
// The other fields hold what a Dispatch event asks of its reader beside that. Unplaced is true where the
// event names another session, an item or a quote whose project it does not tell, or a list that was cut
// short. Quote is true where such a quote is among them, and then the record waits for unread rights too.
// Results are the projects that the results of a check were recorded in, and ResultErr says why the event cannot be shown
// without one of them. Undelivered are the projects of the event that a notice says reached no session, and those
// that the role's name gives in an event of what became of a delivery to a role. In both lists a project that the
// event does not tell stands as "", and the event's own project is left out.
//
// OriginFamily is that of the copy. A record without it can be one of Slack's, so it waits as one. It does not
// count beside Private: the project of the name decides, and the record does not wait as one of Slack.
type RecordedFacts struct {
	OriginFamily      OriginFamily
	Private           *PrivateName
	Projects          []string
	ProjectErr        error
	Login             native.LoginEntry
	MentionedProjects []string
	MentionErr        error
	Unplaced          bool
	Quote             bool
	Results           []string
	ResultErr         error
	Undelivered       []string
}

// JudgeRecorded judges the facts that a caller kept, without the copy's text or subject-only rules.
//
// The record does not say whether a mention that has to be hidden can be cut out, so it counts as one that can.
// A record that names projects is judged by them and by Login alone, also where the event is GitHub's.
// An event of no project, as a person's direct message is that no project protects, is judged by its mentions
// and by what it asks.
// A record of no project that asks nothing is Whole even for a limited member where Judge withholds a
// GitHub or Slack event. Like the copy, a record of Slack waits until the list of private projects is whole.
func JudgeRecorded(reader Reader, private PrivateList, facts RecordedFacts) (Answer, error) {
	worst := private.sightOf(facts.OriginFamily)
	if name := facts.Private; name != nil {
		if name.Err != nil {
			return Withheld, name.Err
		}
		worst = reader.seesPrivate(name.Project, private)
	}
	worst = max(worst, reader.seesLogin(facts.Login))
	verdict := judge(reader, private, worst, facts.Projects, facts.ProjectErr, &eventFacts{undelivered: facts.Undelivered, cut: func(by frameprojects.Reader) ([]byte, bool, error) {
		mentionHidden, resultHidden := false, false
		for _, project := range facts.MentionedProjects {
			mentionHidden = !by.Sees(project) || mentionHidden
		}
		for _, project := range facts.Results {
			resultHidden = !by.SeesResult(project) || resultHidden
		}
		unplacedHidden := false
		switch {
		case facts.Quote:
			unplacedHidden = !by.SeesUnknownQuote()
		case facts.Unplaced:
			unplacedHidden = !by.SeesUnplaced()
		}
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
	if errors.Is(readErr, frameprojects.ErrProtectedProjectsUnread) {
		return Verdict{Answer: Withheld, Err: readErr}
	}
	switch max(worst, reader.projectSight(private, named, readErr)) {
	case hidden:
		return Verdict{Answer: Withheld, Err: readErr}
	case unread:
		return Verdict{Answer: NotNow}
	}
	projects, listed := private.read()
	if readErr != nil || event == nil || listed && len(projects) == 0 && reader.Member == FullMember {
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
	waits := false
	shown, hides, err := event.cut(frameprojects.Reader{
		Session: reader.Session, Replaced: reader.Replaced,
		Sees:              func(project string) bool { return reader.seesMentioned(project, private).now(&waits) },
		SeesResult:        func(project string) bool { return reader.seesResult(project, event.owner, private).now(&waits) },
		SeesUnplaced:      func() bool { return reader.daemon || reader.seesUnplaced(private).now(&waits) },
		SeesUnknownQuote:  func() bool { return reader.seesEvery(private).now(&waits) },
		SeesCutReferences: func() bool { return reader.seesCutReferences(private).now(&waits) },
		KeepsUnsourced:    reader.daemon,
	})
	mayGoOutWhole := waits || reader.Member == FullMember && !listed
	switch {
	case err != nil && mayGoOutWhole:
		return Verdict{Answer: NotNow, Err: err}
	case err != nil:
		return Verdict{Answer: Withheld, Err: err}
	case waits:
		return Verdict{Answer: NotNow}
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
	public := private.State == ListWhole && !slices.Contains(private.Projects, project)
	switch {
	case project != "" && (project == owner || r.names(project)):
		return seen
	case r.awaits(project):
		return unread
	case public && project != "" && (r.NoToken || slices.Contains(r.TokenProjects, project)):
		return seen
	case public && r.CheckTooOld:
		return hidden
	case !r.RightsKnown:
		return unread
	}
	return r.seesUnplaced(private)
}

func (r Reader) seesUnplaced(private PrivateList) sight {
	if _, listed := private.read(); r.Member == FullMember && !listed {
		return unread
	}
	return hidden
}

func (r Reader) seesWhere(project string, private PrivateList, public sight) sight {
	named := r.names(project)
	projects, listed := private.read()
	switch {
	case r.awaits(project):
		return unread
	case !named && public == hidden:
		return hidden
	case private.State == ListPartial:
		return unread
	case named:
		return seen
	case !listed:
		return unread
	case !slices.Contains(projects, project):
		return public
	case r.RightsKnown:
		return hidden
	}
	return unread
}

func (r Reader) names(project string) bool {
	return project != "" && r.RightsKnown && slices.Contains(r.Projects, project)
}

func (r Reader) awaits(project string) bool {
	return project != "" && slices.Contains(r.AwaitingCheck, project)
}

func (r Reader) mayName(project string) bool { return r.names(project) || r.awaits(project) }

func (r Reader) seesBeyondRights() sight {
	if r.Member == FullMember {
		return seen
	}
	if r.RightsKnown {
		return hidden
	}
	return unread
}

func (r Reader) seesLogin(asked native.LoginEntry) sight {
	switch {
	case asked.FulfilledBy(r.names):
		return seen
	case asked.FulfilledBy(r.mayName):
		return unread
	case r.RightsKnown || !asked.Fulfillable():
		return hidden
	}
	return unread
}

func (r Reader) seesEvery(private PrivateList) sight {
	worst := r.seesBeyondRights()
	projects, listed := private.read()
	if !listed {
		return max(worst, unread)
	}
	for _, project := range projects {
		worst = max(worst, r.sees(project, private))
	}
	return worst
}

func (r Reader) seesCutReferences(private PrivateList) sight {
	if private.State == ListWhole && (!r.RightsKnown || len(r.AwaitingCheck) > 0) {
		return hidden
	}
	return r.seesEvery(private)
}

func (r Reader) seesProjectsOf(copied Copy, private PrivateList) sight {
	worst, public := seen, r.seesBeyondRights()
	if copied.isOf(contracts.ChannelEvents) || copied.isOf(contracts.SlackEvents) {
		if copied.ProjectsKnown && !slices.ContainsFunc(copied.Projects, r.mayName) {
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
	source := kind == contracts.GithubEvents && c.text.Source == "github" ||
		kind == contracts.SlackEvents && c.text.Source == "slack" ||
		kind == contracts.ChannelEvents && c.text.Source == "ghostwispr"
	return source || contracts.VisibilityEventFamily(c.frame.Subject()) == kind ||
		contracts.VisibilityEventFamily(c.origin) == kind || contracts.VisibilityEventFamily(c.text.Topic) == kind
}

func (c Copy) isInputTo(sessions []string) bool {
	if len(sessions) == 0 {
		return false
	}
	return slices.ContainsFunc([]string{c.frame.Subject(), c.origin}, func(subject string) bool {
		to := InputSession(subject)
		return to != "" && slices.Contains(sessions, to)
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

// InputSession returns the session that an instruction of the daemon on subject is for. It is empty for
// every other subject.
func InputSession(subject string) string {
	return native.ParseAgentInputSubject(subject).Input.Session
}

// IsAddressedBy reports whether a message on subject is mail for the reader: to its session, to one whose
// direct mail comes to it, to a subagent of either, or to a role. An instruction of the daemon is none.
func (r Reader) IsAddressedBy(subject string) bool {
	return r.Is(Addressee(subject)) || strings.HasPrefix(subject, contracts.RoleTopicPrefix) || strings.HasPrefix(subject, native.RoleMailboxPrefix)
}

// Is reports whether mail to session is mail to r.
func (r Reader) Is(session string) bool {
	return session != "" && (session == r.Session || slices.Contains(r.Addressed, session))
}
