package askreplay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/decisiondoc"
	"github.com/sjawhar/envoy/internal/dispatch/searchterms"
)

// LastPass is the time of the last statistics pass at or before t on the replay's clock, which
// passes over the project's term statistics as a server does: the related-item check reads them
// as the last pass counted them, and a server serves one pass a period of
// searchterms.StatsInterval, each period starting at a multiple of it since the Unix epoch (duty's
// periodBoundary). It is the start of the period t falls in.
func LastPass(t time.Time) time.Time {
	ns, period := t.UnixNano(), searchterms.StatsInterval.Nanoseconds()
	start := ns - ns%period
	if ns%period < 0 {
		start -= period
	}
	return time.Unix(0, start).UTC()
}

// The ask states and kinds the replay reads.
const (
	StateAnswered = "answered"
	KindQuestion  = "question"
	authorSession = "session"
)

// AskAt is what one ask was at a time.
type AskAt struct {
	// Event is the newest state event at or before the time, nil where none is: the asks shadow
	// reads such an ask as not there.
	Event *AskEvent
	// Known is false where no record gives the ask's wording at the time (WordingKnown).
	Known bool
	// Wording is the wording of Event, as the asks shadow reads it, where Known.
	Question string
	Options  []Option
	Multiple bool
	Urgency  string
	// State is Event's state; Answer its answer, on an answered ask alone.
	State  string
	Answer *Answer
}

// Option is one option of an ask's wording, its part id left out.
type Option struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// Exists reports whether the ask stood at the time, as the server's read at a cut finds it.
func (a AskAt) Exists() bool { return a.Event != nil }

// wording is an ask's wording as asof.AsksWordingUnknownStatement compares two: the question,
// the options as JSON with no part id, multiple and urgency.
type wording struct {
	question string
	options  string
	multiple bool
	urgency  string
}

// wordingOf is the wording a payload holds, each member an older payload lacks read as the
// column's default, as the asks shadow reads it (asof's askWordingOf): the question "", the
// options [] (and any value that is no array), multiple false, the urgency "med".
func wordingOf(question *string, options json.RawMessage, multiple *bool, urgency *string) wording {
	w := wording{options: optionsWithoutIDs(options), urgency: "med"}
	if question != nil {
		w.question = *question
	}
	if multiple != nil {
		w.multiple = *multiple
	}
	if urgency != nil {
		w.urgency = *urgency
	}
	return w
}

// optionsWithoutIDs is the JSON array options with no "id" member in any option, in their order
// (asof's optionsWithoutIDs), written in one form so two arrays compare as jsonb does: members of
// an object in any order, numbers by value. A value that is no array reads as [] (asof's
// jsonArray).
func optionsWithoutIDs(options json.RawMessage) string {
	var list []any
	if err := json.Unmarshal(options, &list); err != nil || list == nil {
		return "[]"
	}
	for _, option := range list {
		if object, ok := option.(map[string]any); ok {
			delete(object, "id")
		}
	}
	canonical, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(canonical)
}

// isArray reports whether a JSON value is an array (jsonb_typeof = 'array').
func isArray(value json.RawMessage) bool {
	trimmed := bytes.TrimSpace(value)
	return len(trimmed) > 0 && trimmed[0] == '['
}

// eventWording is the wording a state event left.
func eventWording(e AskEvent) wording { return wordingOf(e.Question, e.Options, e.Multiple, e.Urgency) }

// AskAt is the ask id as it stood at t: its newest state event at or before t (by its place in
// its owner's log, as one owner's events commit in id order) and whether its wording then is
// known.
//
// The wording is unknown by the rule of asof.AsksWordingUnknownStatement over the exported events
// and row: with w the wording of the newest state event at t, the wording just after t by the
// record is that of n, the first state event after t, which for an ask.edited whose previous
// wording records a question is that previous wording (each of options, multiple and urgency it
// does not record read as w's), for any other n its own, and with no n the present row's; where
// that wording is not w, a write with no event (a restore of a decided wording) changed it at a
// time no record gives. An ask whose ask.opened is gone (Opened nil) has, from its creation to its
// first remaining event, a wording no record gives either: an edit's previous is only the wording
// just before that edit, and earlier edits may be gone too; there Event is nil and Known false.
func (c *Corpus) AskAt(id string, t time.Time) AskAt {
	ask := c.Asks[id]
	events := c.askEvents[id]
	at := AskAt{}
	newest := -1
	for index := range events {
		if events[index].At.After(t) {
			break
		}
		newest = index
	}
	if newest < 0 {
		return at
	}
	s := events[newest]
	at.Event = &events[newest]
	w := eventWording(s)
	var after wording
	switch next := newest + 1; {
	case next >= len(events):
		after = wordingOf(ask.Row.Question, ask.Row.Options, ask.Row.Multiple, ask.Row.Urgency)
	case events[next].Type == "ask.edited" && events[next].Previous != nil && events[next].Previous.Question != nil:
		previous := events[next].Previous
		after = w
		after.question = *previous.Question
		if isArray(previous.Options) {
			after.options = optionsWithoutIDs(previous.Options)
		}
		if previous.Multiple != nil {
			after.multiple = *previous.Multiple
		}
		if previous.Urgency != nil {
			after.urgency = *previous.Urgency
		}
	default:
		after = eventWording(events[next])
	}
	at.Known = after == w
	if at.Known {
		at.Question, at.Multiple, at.Urgency = w.question, w.multiple, w.urgency
		_ = json.Unmarshal([]byte(w.options), &at.Options)
	}
	if s.State != nil {
		at.State = *s.State
	}
	if at.State == StateAnswered {
		at.Answer = s.Answer
	}
	return at
}

// WordingKnown reports whether the wording of the ask id at t is one a record gives: false over
// AskAt's unknown spans, and from the creation of an ask whose ask.opened is gone to its first
// remaining event.
func (c *Corpus) WordingKnown(id string, t time.Time) bool {
	at := c.AskAt(id, t)
	if at.Event != nil {
		return at.Known
	}
	ask := c.Asks[id]
	return ask.Opened != nil || t.Before(ask.CreatedAt)
}

// OpenedWording is the wording the ask id was opened with, and false where its ask.opened is gone:
// no later wording and no edit's previous is taken for it.
func (c *Corpus) OpenedWording(id string) (question string, options []Option, known bool) {
	ask := c.Asks[id]
	if ask == nil || ask.Opened == nil {
		return "", nil, false
	}
	w := wordingOf(ask.Opened.Question, ask.Opened.Options, ask.Opened.Multiple, ask.Opened.Urgency)
	_ = json.Unmarshal([]byte(w.options), &options)
	return w.question, options, true
}

// OpenedAt is when the ask id was opened: its ask.opened's time, else its row's creation.
func (c *Corpus) OpenedAt(id string) time.Time {
	ask := c.Asks[id]
	if ask.Opened != nil {
		return ask.Opened.At
	}
	return ask.CreatedAt
}

// IsTrial reports whether the ask id is one the replay tries: a question an agent session opened
// through one of R1's four routes (POST /api/v1 or /api/v2 issues/{key}/asks and
// artifacts/{id}/asks), opened in the window. An ask a document write opened from an `:::ask`
// block holds a block_id (model.Ask.BlockID) and is no trial, the gate never checking it, and an
// approval request is of another kind.
func (c *Corpus) IsTrial(id string) bool {
	ask := c.Asks[id]
	return ask != nil && ask.Kind == KindQuestion && ask.BlockID == nil && ask.Author.Kind == authorSession &&
		c.InWindow(c.OpenedAt(id))
}

// Trials is every ask IsTrial holds, in the order they were opened.
func (c *Corpus) Trials() []string {
	var trials []string
	for _, id := range c.askOrder {
		if c.IsTrial(id) {
			trials = append(trials, id)
		}
	}
	slices.SortStableFunc(trials, func(a, b string) int { return c.OpenedAt(a).Compare(c.OpenedAt(b)) })
	return trials
}

// IsItem reports whether the ask id is an item at t: a question answered at t by the state
// timeline (its newest state event at t), whoever wrote it. A resolved, declined or retracted
// ask is none, and a restored one is again from its restoration.
func (c *Corpus) IsItem(id string, t time.Time) bool {
	ask := c.Asks[id]
	if ask == nil || ask.Kind != KindQuestion {
		return false
	}
	at := c.AskAt(id, t)
	return at.Event != nil && at.State == StateAnswered && at.Answer != nil
}

// ProjectOf is the project an ask is in: its issue's, else its document's.
func (c *Corpus) ProjectOf(id string) string {
	ask := c.Asks[id]
	if ask.IssueKey != nil {
		if issue := c.Issues[*ask.IssueKey]; issue != nil {
			return issue.Project
		}
	}
	return ask.Project
}

// ParentAt is the parent of the issue key at t and the project that parent is in, nil for none.
func (c *Corpus) ParentAt(key string, t time.Time) *ParentAt {
	issue := c.Issues[key]
	if issue == nil {
		return nil
	}
	var parent *ParentAt
	for index := range issue.Parents {
		if issue.Parents[index].At.After(t) {
			break
		}
		parent = &issue.Parents[index]
	}
	if parent == nil || parent.Parent == nil {
		return nil
	}
	return parent
}

// UnderParentInOtherProject reports whether the ask id was opened on an issue whose parent then
// was an issue of another project: the replay leaves that parent's answered asks out of its items,
// and the report names the ask.
func (c *Corpus) UnderParentInOtherProject(id string) bool {
	ask := c.Asks[id]
	if ask == nil || ask.IssueKey == nil {
		return false
	}
	parent := c.ParentAt(*ask.IssueKey, c.OpenedAt(id))
	return parent != nil && parent.ParentProject != nil && *parent.ParentProject != c.ProjectOf(id)
}

// AskItems is every ask of the project that is an item at t, but the ask except.
func (c *Corpus) AskItems(project string, t time.Time, except string) []string {
	var items []string
	for _, id := range c.askOrder {
		if id != except && c.ProjectOf(id) == project && c.IsItem(id, t) {
			items = append(items, id)
		}
	}
	return items
}

// PostAt is what one post was at a time.
type PostAt struct {
	// Exists is false before the post's first state event.
	Exists bool
	// Known is false where no record holds its text: a deleted post before its delete, and a
	// body its event cut that no history row and no present row keeps
	// (asof.CommentBodiesNotGivenStatement).
	Known bool
	Text  string
}

// PostAt is the post id as it stood at t.
func (c *Corpus) PostAt(id string, t time.Time) PostAt {
	post := c.Posts[id]
	at := PostAt{}
	for _, text := range post.Texts {
		if text.At.After(t) {
			break
		}
		at.Exists = true
		at.Known = text.Body != nil
		at.Text = ""
		if text.Body != nil {
			at.Text = *text.Body
		}
	}
	return at
}

// ProjectOfPost is the project a post is in.
func (c *Corpus) ProjectOfPost(id string) string {
	post := c.Posts[id]
	if post.IssueKey != nil {
		if issue := c.Issues[*post.IssueKey]; issue != nil {
			return issue.Project
		}
	}
	return post.Project
}

// NameAt is the name of the document id at t, and false before the document was made.
func (c *Corpus) NameAt(id string, t time.Time) (string, bool) {
	document := c.Documents[id]
	if document == nil || t.Before(document.CreatedAt) {
		return "", false
	}
	name := document.Names[0].Name
	for _, named := range document.Names {
		if named.At.After(t) {
			break
		}
		name = named.Name
	}
	return name, true
}

// VersionAt is the version of the document id current at t, nil where none is: of the versions at
// or before t, the latest, and of versions sharing that time the highest number, as the
// historical read takes it (api/document_as_of.go). A lower version of such a tie is never
// current.
func (c *Corpus) VersionAt(id string, t time.Time) *Version {
	if current := c.versionAt(id, t); current != nil {
		return &current.Version
	}
	return nil
}

func (c *Corpus) versionAt(id string, t time.Time) *versionRecord {
	var current *versionRecord
	versions := c.versions[id]
	for index := range versions {
		version := &versions[index]
		if version.At.After(t) {
			continue
		}
		if current == nil || version.At.After(current.At) || version.At.Equal(current.At) && version.Number > current.Number {
			current = version
		}
	}
	return current
}

// MarkdownAt is the text of the document id at t, its words as the term statistics and the
// decisions arm read them: the markdown of the version current then (VersionAt), nil where none is
// or where it holds no words (a file, or a version withheld whole). The export reads a document
// other than a decisions.md only at the statistics passes (records.go), and a version it did not
// read is an error naming the document and the version, never an empty text: the replay reads
// such a document at a pass alone. The text of a stored version of a corpus read from a file is
// read back from that file at each call (ReadCorpus).
func (c *Corpus) MarkdownAt(id string, t time.Time) (*string, error) {
	return c.markdown(c.versionAt(id, t))
}

// markdown is the text of a version as MarkdownAt gives it, and every read of a version's text
// goes through it: a stored version of a corpus read from a file holds its text in that file.
func (c *Corpus) markdown(version *versionRecord) (*string, error) {
	if version == nil {
		return nil, nil
	}
	switch version.Form {
	case FormUnread:
		return nil, fmt.Errorf("document %s: version %d was not read by the export", version.Document, version.Number)
	case FormMarkdown:
		if version.length > 0 {
			return c.storedMarkdown(version)
		}
		return version.Markdown, nil
	default:
		return nil, nil
	}
}

// DecisionsDocumentAt is the decisions document of the issue key at t, as the Decisions view finds
// it then: the issue's document at the slug decisions-md, else the one document of kind doc of
// the issue named decisions.md at t (by its artifact.renamed history, as asof/shadows_documents.go
// reads a document's name at a cut); "" where it has none, or more than one so named.
func (c *Corpus) DecisionsDocumentAt(key string, t time.Time) string {
	var named []string
	roleSlug := decisiondoc.RoleSlug()
	for _, id := range c.documentOrder {
		document := c.Documents[id]
		if document.IssueKey == nil || *document.IssueKey != key || t.Before(document.CreatedAt) {
			continue
		}
		if document.Slug == roleSlug {
			return id
		}
		if name, _ := c.NameAt(id, t); document.Kind == "doc" && name == decisiondoc.DocumentName {
			named = append(named, id)
		}
	}
	if len(named) == 1 {
		return named[0]
	}
	return ""
}

// DecisionItem is one decision section that is an item at a time: the section and the version of
// the decisions document it was read from.
type DecisionItem struct {
	Issue    string
	Document string
	Version  int
	Section
}

// DecisionItems is every decision section of the project that is an item at t: of each issue of
// the project then, its decisions document at t, at the version current then (MarkdownAt), each
// `##` section outside `## Replaced` (DecisionSections). A version that holds no markdown (a file,
// or one withheld whole) gives none.
func (c *Corpus) DecisionItems(project string, t time.Time) ([]DecisionItem, error) {
	keys := make([]string, 0, len(c.Issues))
	for key, issue := range c.Issues {
		if issue.Project == project && !t.Before(issue.CreatedAt) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var items []DecisionItem
	for _, key := range keys {
		document := c.DecisionsDocumentAt(key, t)
		if document == "" {
			continue
		}
		version := c.versionAt(document, t)
		markdown, err := c.markdown(version)
		if err != nil {
			return nil, err
		}
		if markdown == nil {
			continue
		}
		sections, err := DecisionSections(*markdown)
		if err != nil {
			return nil, err
		}
		for _, section := range sections {
			if !section.Replaced {
				items = append(items, DecisionItem{Issue: key, Document: document, Version: version.Number, Section: section})
			}
		}
	}
	return items, nil
}

// TrialStatus is how the replay counts a replayed ask.
type TrialStatus struct {
	// NoTrial is set where the ask is counted neither in the numerator nor the denominator: its
	// own opening wording is unknown, or an item of its project has a wording unknown at its time
	// (an answered ask), or an ask of its project has one at the time of the last statistics pass
	// before it (the issue gate prices a term that pass did not count rather than probe it,
	// priceUnknownTerms, so a wording counted at that pass reaches the trial). Reason says which,
	// naming the ask.
	NoTrial bool
	Reason  string
	// Unresolved is set where a post of the ask's project, which the term statistics count, has a
	// text no record holds at the time of the last statistics pass before it: the table counts
	// such a trial as refused with no settling pair at every bar. Posts names them.
	Unresolved bool
	Posts      []string
	// Pass is the time of that last statistics pass.
	Pass time.Time
}

// StatusOf is how the replay counts the replayed ask id.
func (c *Corpus) StatusOf(id string) TrialStatus {
	opened := c.OpenedAt(id)
	project := c.ProjectOf(id)
	status := TrialStatus{Pass: LastPass(opened)}
	if _, _, known := c.OpenedWording(id); !known {
		status.NoTrial, status.Reason = true, "its own opening wording is unknown"
	}
	for _, other := range c.askOrder {
		if other == id || c.ProjectOf(other) != project || status.NoTrial {
			continue
		}
		if c.IsItem(other, opened) && !c.WordingKnown(other, opened) {
			status.NoTrial, status.Reason = true, "the wording of item "+other+" is unknown at its time"
		} else if c.existsAt(other, status.Pass) && !c.WordingKnown(other, status.Pass) {
			status.NoTrial, status.Reason = true, "the wording of ask "+other+" is unknown at the last statistics pass"
		}
	}
	for _, post := range c.postOrder {
		if c.ProjectOfPost(post) != project {
			continue
		}
		if at := c.PostAt(post, status.Pass); at.Exists && !at.Known {
			status.Unresolved = true
			status.Posts = append(status.Posts, post)
		}
	}
	return status
}

// existsAt reports whether the ask id stood at t: from its first state event on, or from its
// creation for an ask whose ask.opened is gone.
func (c *Corpus) existsAt(id string, t time.Time) bool {
	if c.AskAt(id, t).Event != nil {
		return true
	}
	return c.Asks[id].Opened == nil && !t.Before(c.Asks[id].CreatedAt)
}
