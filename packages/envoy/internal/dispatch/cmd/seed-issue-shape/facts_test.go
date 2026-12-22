package seedissueshape

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The facts of a shape (dispatch://INFRA-7290/artifact/facts-contract-md §4): what production's
// reads answer of an issue and of an artifact beyond the counts a shape gives, as the census read
// them (§2, §3) with each actor materialised (§1), and loadgen issue-reads-shapes carries them
// (loadtest's seedIssueFacts and seedArtifactFacts, whose JSON names these types mirror). The seed
// writes each actor as it is given, verbatim, and knows no signature. A shape with no facts, as
// every shape file before them, is seeded as it was before.

// IssueFacts is an issue's facts (§2): its row's own columns, its claim and its route as the
// roster judges them, the rows of its other tables, its project's default repository, the issues
// above it, its children by the tuple of their facts and its asks by the tuple of theirs.
type IssueFacts struct {
	Status             string             `json:"status"`
	Priority           *int               `json:"priority"`
	Repo               bool               `json:"repo"`
	Assignee           bool               `json:"assignee"`
	Closed             bool               `json:"closed"`
	Labels             int                `json:"labels"`
	CreatedBy          json.RawMessage    `json:"created_by,omitempty"`
	Claim              *ClaimFacts        `json:"claim"`
	Route              *RouteFacts        `json:"route"`
	BlockedBy          int                `json:"blocked_by"`
	ExternalLinks      map[string]int     `json:"external_links"`
	DesignGates        []DesignGateFacts  `json:"design_gates"`
	PullRequest        *string            `json:"pull_request"`
	Tasks              *TasksFacts        `json:"tasks"`
	Advances           IssueAdvancesFacts `json:"advances"`
	Components         *ComponentsFacts   `json:"components"`
	ProjectDefaultRepo bool               `json:"project_default_repo"`
	Ancestors          []AncestorFacts    `json:"ancestors"`
	Children           []ChildGroup       `json:"children"`
	Asks               []AskGroup         `json:"asks"`
}

// ClaimFacts is an issue's claim: its actor, whose id is the shape's claim holder, and for a
// session's the state the roster holds it in (live, unresponsive, gone), nil for any other.
type ClaimFacts struct {
	Actor  json.RawMessage `json:"actor,omitempty"`
	Holder *string         `json:"holder"`
}

// RouteFacts is an issue's route: its form (role, session, other) and its holder's state in the
// roster (live, unresponsive, absent).
type RouteFacts struct {
	Form   string `json:"form"`
	Holder string `json:"holder"`
}

// DesignGateFacts is one design gate of an issue: its step and whether the gate holds it.
type DesignGateFacts struct {
	Step  string `json:"step"`
	Holds *bool  `json:"holds"`
}

// TasksFacts is an issue's task count.
type TasksFacts struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// AdvancesFacts is an issue's newest advances tuples to priorities, and how many of them are
// asserted to a live priority.
type AdvancesFacts struct {
	Tuples int `json:"tuples"`
	Live   int `json:"live"`
}

// IssueAdvancesFacts is an issue's own advances and, where set, Answered: how many advances
// production's issue read answered of it, the union of its own live priorities and those of the
// issues above it, which loadgen issue-reads-shapes reads from skeletons.json (answerAdvances),
// since the census counts each level's alone (writeAdvances).
type IssueAdvancesFacts struct {
	AdvancesFacts
	Answered *int `json:"answered,omitempty"`
}

// ComponentsFacts is an issue's own issue_components row: its mode, whether it gives a reason,
// its members, and how many of them a components row knows.
type ComponentsFacts struct {
	Mode    string `json:"mode"`
	Reason  bool   `json:"reason"`
	Members int    `json:"members"`
	Known   int    `json:"known"`
}

// AncestorFacts is one issue of the walk up the parent chain from an issue, nearest first: whether
// it is in the issue's project, whether it has its own priority and repository, and its own
// advances and components.
type AncestorFacts struct {
	SameProject bool             `json:"same_project"`
	Priority    bool             `json:"priority"`
	Repo        bool             `json:"repo"`
	Advances    AdvancesFacts    `json:"advances"`
	Components  *ComponentsFacts `json:"components"`
}

// ChildGroup is N of an issue's direct children of one tuple: their status, their external links
// by kind, their own blocked_by links (needs), and their claim's actor (JSON null for none).
type ChildGroup struct {
	N      int             `json:"n"`
	Status string          `json:"status"`
	Links  map[string]int  `json:"links"`
	Needs  int             `json:"needs"`
	Claim  json.RawMessage `json:"claim,omitempty"`
}

// AskGroup is N of an issue's own asks of one tuple (§2): their state as their node reads it, kind,
// whether an ask block made them, their options, urgency and hand-on, anchor and edit, the
// documents an approval names and whether one moved, their replies with the newest's author and
// turn, their author, and their answer and resolution.
type AskGroup struct {
	N                 int             `json:"n"`
	State             string          `json:"state"`
	Kind              string          `json:"kind"`
	Block             bool            `json:"block"`
	Options           int             `json:"options"`
	Multiple          bool            `json:"multiple"`
	Urgency           string          `json:"urgency"`
	AskedOf           bool            `json:"asked_of"`
	Anchored          bool            `json:"anchored"`
	Edited            bool            `json:"edited"`
	ApprovalDocuments int             `json:"approval_documents"`
	ApprovalMoved     bool            `json:"approval_moved"`
	Replies           int             `json:"replies"`
	LastTurn          *string         `json:"last_turn"`
	AnswerSelected    *int            `json:"answer_selected"`
	AnswerText        bool            `json:"answer_text"`
	Resolution        bool            `json:"resolution"`
	Author            json.RawMessage `json:"author,omitempty"`
	LastReply         json.RawMessage `json:"last_reply,omitempty"`
}

// ArtifactFacts is an artifact's facts (§3), less the versions its reads name with facts of their
// own: its creator, the versions by their authors (each group's authors one list, written as a
// version's authors), how many have a summary, how many stored as Markdown have a mime, how many
// are named, the versions stored as bytes by their mime, and a document's approval.
type ArtifactFacts struct {
	CreatedBy     json.RawMessage `json:"created_by,omitempty"`
	Authors       []AuthorsGroup  `json:"authors"`
	Summaries     int             `json:"summaries"`
	MarkdownMimes int             `json:"markdown_mimes"`
	Named         int             `json:"named"`
	Mimes         []MimeGroup     `json:"mimes"`
	Approval      *ApprovalFacts  `json:"approval"`
}

// AuthorsGroup is N versions whose authors are Authors, a list of actors, or JSON null.
type AuthorsGroup struct {
	N       int             `json:"n"`
	Authors json.RawMessage `json:"authors,omitempty"`
}

// MimeGroup is N versions stored as bytes whose mime column is Mime (nil for null).
type MimeGroup struct {
	N    int     `json:"n"`
	Mime *string `json:"mime"`
}

// ApprovalFacts is a document's reviews, its latest one, and the open approval request naming it.
type ApprovalFacts struct {
	Reviews int                   `json:"reviews"`
	Latest  *ReviewFacts          `json:"latest"`
	Request *ApprovalRequestFacts `json:"request"`
}

// ReviewFacts is a document's latest review: its state and kind, how many versions it is behind
// the newest, its actor, and whether it gives a reason, an ask, an event seq and a content hash.
type ReviewFacts struct {
	State  string          `json:"state"`
	Kind   string          `json:"kind"`
	Behind int             `json:"behind"`
	Reason bool            `json:"reason"`
	Ask    bool            `json:"ask"`
	Seq    bool            `json:"seq"`
	SHA256 bool            `json:"sha256"`
	Actor  json.RawMessage `json:"actor,omitempty"`
}

// ApprovalRequestFacts is the open approval request naming a document: the documents it names,
// whether one moved past its requested version, its replies, the newest's turn, whether that reply
// handed it back, and its author.
type ApprovalRequestFacts struct {
	Documents  int             `json:"documents"`
	Moved      bool            `json:"moved"`
	Replies    int             `json:"replies"`
	LastTurn   *string         `json:"last_turn"`
	HandedBack bool            `json:"handed_back"`
	Author     json.RawMessage `json:"author,omitempty"`
}

// ownFacts says the read names its version with facts of its own (§4: summary and named are
// present exactly then, beside its authors), the test loadtest's plannedAuthors makes too.
func (r VersionRead) ownFacts() bool {
	return r.Authors != nil || r.Summary != nil || r.Named != nil
}

// actorJSON is an actor as a row stores it, the jsonb the shape gives written as it is, or
// fallback where the shape gives none.
func actorJSON(actor json.RawMessage, fallback string) string {
	if len(actor) == 0 {
		return fallback
	}
	return string(actor)
}

// decodedActor is the actor stored as raw, as model.Actor reads it, for an event's payload, which
// names an actor in the server's own encoding; nil for JSON null or a value no actor decodes from.
func decodedActor(raw string) *model.Actor {
	var actor *model.Actor
	if json.Unmarshal([]byte(raw), &actor) != nil {
		return nil
	}
	return actor
}

// listOrNull says raw, an actor list as a version's authors stores it, is a JSON array or null.
func listOrNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && (trimmed[0] == '[' || bytes.Equal(trimmed, []byte("null")))
}

// The values the facts name that the store checks (issue_components, design_gates,
// pull_request_heads, asks, comments, artifact_reviews) or that the reads judge by
// (route_roster's states, model.ParseRoute's forms).
var (
	componentModes  = []string{"explicit", "none"}
	gateSteps       = []string{"decisions", "criteria", "spec"}
	pullStates      = []string{"open", "merged", "closed"}
	routeForms      = []string{"role", "session", "other"}
	routeHolders    = []string{"live", "unresponsive", "absent"}
	claimHolders    = []string{"live", "unresponsive", "gone"}
	askStates       = []string{"open", "answered", "resolved"}
	askKinds        = []string{"question", "approval"}
	turns           = []string{"human", "agent"}
	reviewStates    = []string{"approved", "changes_requested"}
	reviewKinds     = []string{"person", "plan_review"}
	ancestorProject = "ANC"
)

// issueDocuments is the documents of the shape's issue the shape holds, in its order.
func (s Shape) issueDocuments() []Artifact {
	artifacts := s.Artifacts
	if s.aggregate() {
		artifacts = s.aggregateArtifacts()
	}
	var documents []Artifact
	for _, a := range artifacts {
		if kind, owner := a.owner(ownerIssue, s.Key); kind == ownerIssue && owner == s.Key && a.Kind == "doc" {
			documents = append(documents, a)
		}
	}
	return documents
}

// factsRefusal is the first fact of the shape's issue the seed cannot write, or "": a count below
// 0, a value the store's checks refuse, more ancestors than the walks climb (refs.IssueDepthCap),
// advances answered of fewer or more priorities than the levels' live ones can make, an ask group
// making block asks where the issue holds no document the writes do not upload, and more replies
// than the issue's comments, which count them. An ancestor of another project below one of the
// issue's is written: the walks stop only at the cap. An approval naming more documents than the
// issue holds is written, naming removed ones past those (approvalOf).
func (s Shape) factsRefusal() string {
	f := s.Facts
	if f == nil {
		return ""
	}
	type count struct {
		name  string
		count int
	}
	counts := []count{{"facts.labels", f.Labels}, {"facts.blocked_by", f.BlockedBy}}
	for _, kind := range slices.Sorted(maps.Keys(f.ExternalLinks)) {
		counts = append(counts, count{"facts.external_links." + kind, f.ExternalLinks[kind]})
	}
	if f.Tasks != nil {
		counts = append(counts, count{"facts.tasks.done", f.Tasks.Done}, count{"facts.tasks.total", f.Tasks.Total})
	}
	for index, g := range f.Children {
		name := fmt.Sprintf("facts.children[%d]", index)
		counts = append(counts, count{name + ".n", g.N}, count{name + ".needs", g.Needs})
		for _, kind := range slices.Sorted(maps.Keys(g.Links)) {
			counts = append(counts, count{name + ".links." + kind, g.Links[kind]})
		}
	}
	for index, g := range f.Asks {
		name := fmt.Sprintf("facts.asks[%d]", index)
		counts = append(counts, count{name + ".n", g.N}, count{name + ".options", g.Options},
			count{name + ".approval_documents", g.ApprovalDocuments}, count{name + ".replies", g.Replies})
		if g.AnswerSelected != nil {
			counts = append(counts, count{name + ".answer_selected", *g.AnswerSelected})
		}
	}
	for _, c := range counts {
		if c.count < 0 {
			return c.name + " is below 0"
		}
	}
	switch {
	case f.Priority != nil && (*f.Priority < 0 || *f.Priority > 3):
		return fmt.Sprintf("facts.priority %d is outside 0 to 3", *f.Priority)
	case f.Tasks != nil && f.Tasks.Done > f.Tasks.Total:
		return "facts.tasks.done is more than facts.tasks.total"
	case len(f.Ancestors) > refs.IssueDepthCap:
		return fmt.Sprintf("facts.ancestors holds %d issues, past refs.IssueDepthCap, %d", len(f.Ancestors), refs.IssueDepthCap)
	case f.PullRequest != nil && !slices.Contains(pullStates, *f.PullRequest):
		return fmt.Sprintf("facts.pull_request %q is not open, merged or closed", *f.PullRequest)
	case f.Route != nil && (!slices.Contains(routeForms, f.Route.Form) || !slices.Contains(routeHolders, f.Route.Holder)):
		return fmt.Sprintf("facts.route %+v is no form of role, session or other held live, unresponsive or absent", *f.Route)
	case f.Claim != nil && f.Claim.Holder != nil && !slices.Contains(claimHolders, *f.Claim.Holder):
		return fmt.Sprintf("facts.claim.holder %q is not live, unresponsive or gone", *f.Claim.Holder)
	}
	if refusal := advancesRefusal("facts.advances", f.Advances.AdvancesFacts); refusal != "" {
		return refusal
	}
	if refusal := componentsRefusal("facts.components", f.Components); refusal != "" {
		return refusal
	}
	for index, ancestor := range f.Ancestors {
		name := fmt.Sprintf("facts.ancestors[%d]", index)
		if refusal := advancesRefusal(name+".advances", ancestor.Advances); refusal != "" {
			return refusal
		}
		if refusal := componentsRefusal(name+".components", ancestor.Components); refusal != "" {
			return refusal
		}
	}
	if refusal := answeredRefusal(f); refusal != "" {
		return refusal
	}
	steps := map[string]bool{}
	for _, gate := range f.DesignGates {
		switch {
		case !slices.Contains(gateSteps, gate.Step):
			return fmt.Sprintf("facts.design_gates names the step %q, not decisions, criteria or spec", gate.Step)
		case steps[gate.Step]:
			return fmt.Sprintf("facts.design_gates names the step %s twice", gate.Step)
		}
		steps[gate.Step] = true
	}
	documents := s.issueDocuments()
	unloaded := slices.ContainsFunc(documents, func(a Artifact) bool { return !a.TextTarget })
	replies := 0
	for index, g := range f.Asks {
		name := fmt.Sprintf("facts.asks[%d]", index)
		switch {
		case !slices.Contains(askStates, g.State):
			return fmt.Sprintf("%s.state %q is not open, answered or resolved", name, g.State)
		case !slices.Contains(askKinds, g.Kind):
			return fmt.Sprintf("%s.kind %q is neither question nor approval", name, g.Kind)
		case g.Kind == "approval" && g.ApprovalDocuments < 1:
			return name + " is an approval naming no document"
		case g.Kind == "question" && g.ApprovalDocuments > 0:
			return name + " is a question naming documents to approve"
		case g.LastTurn != nil && !slices.Contains(turns, *g.LastTurn):
			return fmt.Sprintf("%s.last_turn %q is neither human nor agent", name, *g.LastTurn)
		// A decided block ask may name a document the writes upload, by a block id no upload's
		// text holds: production keeps such asks after their block left the document, and the
		// upload's settlement changes no decided ask (docs' reconcileAskBlocks). An open one would
		// be the settlement's to retract, so it needs a document no upload touches.
		case g.Block && g.N > 0 && len(documents) == 0:
			return name + " makes block asks, and the issue holds no document to hold their blocks"
		case g.Block && g.N > 0 && g.State == "open" && !unloaded:
			return name + " makes open block asks, and the issue holds no document the run's writes do not upload to hold their blocks"
		}
		replies += g.N * g.Replies
	}
	if replies > s.OwnComments {
		return fmt.Sprintf("facts.asks reply %d times, more than own_comments, %d, which counts every reply", replies, s.OwnComments)
	}
	return ""
}

// advancesRefusal refuses advances that count more live tuples than tuples.
func advancesRefusal(name string, a AdvancesFacts) string {
	switch {
	case a.Tuples < 0 || a.Live < 0:
		return name + " is below 0"
	case a.Live > a.Tuples:
		return name + ".live is more than its tuples"
	}
	return ""
}

// answeredRefusal refuses advances answered (facts.advances.answered) of fewer priorities than the
// level of the most live ones advances, or of more than every level's live ones together: the
// union writeAdvances makes holds each level's live priorities, and no more than all of them.
func answeredRefusal(f *IssueFacts) string {
	answered := f.Advances.Answered
	if answered == nil {
		return ""
	}
	largest, sum := f.Advances.Live, f.Advances.Live
	for _, ancestor := range f.Ancestors {
		largest, sum = max(largest, ancestor.Advances.Live), sum+ancestor.Advances.Live
	}
	switch {
	case *answered < largest:
		return fmt.Sprintf("facts.advances.answered %d is below %d, the live advances of its largest level", *answered, largest)
	case *answered > sum:
		return fmt.Sprintf("facts.advances.answered %d is above %d, the live advances of every level together", *answered, sum)
	}
	return ""
}

// componentsRefusal refuses components the store's checks refuse (a mode not explicit or none, a
// mode none with no reason) or whose known members are more than its members.
func componentsRefusal(name string, c *ComponentsFacts) string {
	switch {
	case c == nil:
		return ""
	case c.Members < 0 || c.Known < 0:
		return name + " is below 0"
	case !slices.Contains(componentModes, c.Mode):
		return fmt.Sprintf("%s.mode %q is neither explicit nor none", name, c.Mode)
	case c.Mode == "none" && !c.Reason:
		return name + " is of mode none, which a reason goes with"
	case c.Known > c.Members:
		return name + ".known is more than its members"
	}
	return ""
}

// factsRefusal is the first fact of an artifact the seed cannot write, or "": a count below 0,
// authors that are no list (a version's authors), an approval of what is no document, a review the
// store's checks refuse or of a version below 1, and a request naming no document or handed back
// with no reply.
func (a Artifact) factsRefusal(name string) string {
	for _, r := range a.Reads {
		if r.ownFacts() && r.Authors != nil && !listOrNull(r.Authors) {
			return fmt.Sprintf("%s: version %d's authors are neither a list nor null", name, r.Number)
		}
	}
	f := a.Facts
	if f == nil {
		return ""
	}
	if f.Summaries < 0 || f.MarkdownMimes < 0 || f.Named < 0 {
		return name + ": a count of its facts is below 0"
	}
	for index, g := range f.Authors {
		switch {
		case g.N < 0:
			return fmt.Sprintf("%s: authors group %d is below 0", name, index)
		case !listOrNull(g.Authors):
			return fmt.Sprintf("%s: authors group %d's authors are neither a list nor null", name, index)
		}
	}
	for index, g := range f.Mimes {
		if g.N < 0 {
			return fmt.Sprintf("%s: mime group %d is below 0", name, index)
		}
	}
	approval := f.Approval
	if approval == nil {
		return ""
	}
	if a.Kind != "doc" {
		return name + ": only a document has an approval"
	}
	if approval.Reviews < 0 || (approval.Latest != nil) != (approval.Reviews > 0) {
		return name + ": an approval has a latest review exactly when it has reviews"
	}
	if latest := approval.Latest; latest != nil {
		switch {
		case !slices.Contains(reviewStates, latest.State):
			return fmt.Sprintf("%s: review state %q is neither approved nor changes_requested", name, latest.State)
		case !slices.Contains(reviewKinds, latest.Kind):
			return fmt.Sprintf("%s: review kind %q is neither person nor plan_review", name, latest.Kind)
		case latest.Behind < 0 || a.newest()-latest.Behind < 1:
			return fmt.Sprintf("%s: its latest review is %d versions behind its newest, %d", name, latest.Behind, a.newest())
		}
	}
	if request := approval.Request; request != nil {
		switch {
		case request.Documents < 1 || request.Replies < 0:
			return name + ": an approval request names a document and no fewer than 0 replies"
		case request.LastTurn != nil && !slices.Contains(turns, *request.LastTurn):
			return fmt.Sprintf("%s: its approval request's last_turn %q is neither human nor agent", name, *request.LastTurn)
		case request.HandedBack && request.Replies < 1:
			return name + ": its approval request is handed back with no reply"
		}
	}
	return ""
}

// todayAuthors is the authors every version of an artifact with no facts holds: the seed's actor.
const todayAuthors = "[" + shapeActor + "]"

// markdownMime is the mime column of a Markdown version that has one: a variable, since a
// version's mime column is a pointer to it.
var markdownMime = "text/markdown"

// dealing is the facts of an artifact's versions no read names with facts of its own, dealt by the
// rule of dispatch://INFRA-7290/artifact/facts-contract-md §5 (Versions): those versions, from the
// first to the newest in ascending number (the newest a text target leaves to the run's writes
// among them), take the authors groups in their order, the first group's n versions first; the
// first `summaries` of them a summary, the first `named` the name; of those stored as Markdown the
// first `markdown_mimes` the mime text/markdown and the rest none; and those stored as bytes the
// mime groups in their order. loadtest's plannedAuthors (loadtest/issue_reads_writes.go) is the
// writes' copy of the rule for authors, by which the writes give a version they upload the authors
// this seed would have written: a change to the one is a change to the other. place, markdown and
// stored are each version's place among those versions, among those of them stored as Markdown and
// among those stored as bytes, from 0, by its number less first; -1 for a version a read names with
// its own facts.
type dealing struct {
	facts                   *ArtifactFacts
	first                   int
	place, markdown, stored []int
}

// newDealing deals a's facts over its versions, nil for an artifact with none. reads are a's
// reads by number.
func (a Artifact) newDealing(reads map[int]VersionRead) *dealing {
	if a.Facts == nil {
		return nil
	}
	first, newest := a.first(), a.newest()
	d := &dealing{facts: a.Facts, first: first}
	size := max(newest-first+1, 0)
	d.place, d.markdown, d.stored = make([]int, size), make([]int, size), make([]int, size)
	var place, markdown, stored int
	for number := first; number <= newest; number++ {
		index := number - first
		r, held := reads[number]
		if held && r.ownFacts() {
			d.place[index], d.markdown[index], d.stored[index] = -1, -1, -1
			continue
		}
		d.place[index], d.markdown[index], d.stored[index] = place, -1, -1
		place++
		if (held && r.Representation == representationMarkdown) || (!held && a.Kind == "doc") {
			d.markdown[index] = markdown
			markdown++
		} else {
			d.stored[index] = stored
			stored++
		}
	}
	return d
}

// rowFacts sets version's authors, summary, name and mime column: a read's own where it names the
// version with them, the dealing's where the artifact has facts (today's authors where the authors
// groups run out, and today's mime where the mime groups do), and today's where it has none: the
// seed's actor, a summary, the name of version 1 alone, and the mime of the version's bytes, or
// text/markdown.
func (d *dealing) rowFacts(version *plannedVersion, read *VersionRead) {
	summary := "Version " + strconv.Itoa(version.number)
	today := &markdownMime
	if !version.markdown {
		mime := version.mime
		today = &mime
	}
	switch {
	case read != nil && read.ownFacts():
		version.authors = cmp.Or(string(read.Authors), "null")
		if read.Summary != nil && *read.Summary {
			version.summary = &summary
		}
		version.named = read.Named != nil && *read.Named
		version.storedMime = read.StoredMime
	case d == nil:
		version.authors, version.summary, version.named, version.storedMime = todayAuthors, &summary, version.number == 1, today
	default:
		index := version.number - d.first
		place := d.place[index]
		version.authors = todayAuthors
		for _, g := range d.facts.Authors {
			if place < g.N {
				version.authors = string(g.Authors)
				break
			}
			place -= g.N
		}
		if d.place[index] < d.facts.Summaries {
			version.summary = &summary
		}
		version.named = d.place[index] < d.facts.Named
		if version.markdown {
			if d.markdown[index] < d.facts.MarkdownMimes {
				version.storedMime = &markdownMime
			}
			return
		}
		version.storedMime = today
		stored := d.stored[index]
		for _, g := range d.facts.Mimes {
			if stored < g.N {
				version.storedMime = g.Mime
				break
			}
			stored -= g.N
		}
	}
}

// placeholder is the next number of kind's placeholders, from 1: repo-1, priority-1, comp-1, ...
func (s *seeder) placeholder(kind string) int {
	s.placeholders[kind]++
	return s.placeholders[kind]
}

// factsIssue sets issue's row from facts (§5, Issue row): its status, priority, repository,
// assignee, closing an hour after its creation, labels, creator and task count, whose version is
// the newest of its primary document (tasksVersion) and which writeIssues stamps, so the boot's
// recount leaves it.
func (s *seeder) factsIssue(issue *seedIssue, f *IssueFacts, tasksVersion int) {
	issue.status = cmp.Or(f.Status, issue.status)
	issue.priority = f.Priority
	if f.Repo {
		repo := "repo-" + strconv.Itoa(s.placeholder("repo"))
		issue.repo = &repo
	}
	if f.Assignee {
		assignee := "assignee-" + strconv.Itoa(s.placeholder("assignee")) + "@example.com"
		issue.assignee = &assignee
	}
	if f.Closed {
		closed := issue.createdAt.Add(time.Hour)
		issue.closedAt = &closed
	}
	issue.labels = f.Labels
	issue.createdBy = actorJSON(f.CreatedBy, shapeActor)
	if f.Tasks != nil {
		issue.tasks = &[3]int{f.Tasks.Done, f.Tasks.Total, tasksVersion}
	}
}

// primaryNewest is the number of the newest version of the shape's issue's primary document, 0
// where it holds none.
func (s Shape) primaryNewest() int {
	for _, a := range s.issueDocuments() {
		if a.Primary {
			return a.newest()
		}
	}
	return 0
}

// rosterSession is one session of the route roster's row, as envoy.Session's JSON names it.
type rosterSession struct {
	SessionID    string   `json:"session_id"`
	Title        string   `json:"title"`
	Dir          string   `json:"dir"`
	MachineID    string   `json:"machine_id"`
	Host         string   `json:"host"`
	Roles        []string `json:"roles"`
	Capabilities []string `json:"capabilities"`
	LastSeen     int64    `json:"last_seen"`
	State        string   `json:"state"`
}

// writeRoster writes the one route_roster row (§5, route_roster) when a shape has facts: answered,
// sent now and fresh until 9999, so a server reads it and never asks the listener, listing a
// session for each claim whose holder is live or unresponsive (the claim's session) and for each
// route whose holder is (the session a session route names, or one holding a role route's role),
// in the state the facts give, last seen now. A claim or a route of no such holder is judged
// against the row as production's was: gone, no holder.
func (s *seeder) writeRoster(ctx context.Context, tx pgx.Tx, shapes []Shape, issues map[string]*seedIssue) error {
	sessions := []rosterSession{}
	listed := map[string]bool{}
	seen := s.now.UnixMilli()
	list := func(id, state string, roles []string) {
		if listed[id] || (state != "live" && state != "unresponsive") {
			return
		}
		listed[id] = true
		sessions = append(sessions, rosterSession{SessionID: id, Title: "Session " + id, Dir: "/work/" + id, MachineID: "machine-1",
			Host: "machine-1", Roles: roles, Capabilities: []string{}, LastSeen: seen, State: state})
	}
	factual := false
	for _, shape := range shapes {
		f := shape.Facts
		if f == nil || shape.Key == "" {
			continue
		}
		factual = true
		issue := issues[shape.Key]
		if f.Claim != nil && f.Claim.Holder != nil && issue.claim != nil {
			if actor := decodedActor(issue.claim.actor); actor != nil && actor.Kind == "session" {
				list(actor.ID, *f.Claim.Holder, []string{})
			}
		}
		if f.Route != nil && shape.Route != "" {
			if f.Route.Form == "role" {
				list("holder-of-"+shape.Route, f.Route.Holder, []string{shape.Route})
			} else {
				list(shape.Route, f.Route.Holder, []string{})
			}
		}
	}
	if !factual {
		return nil
	}
	encoded, err := json.Marshal(sessions)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into route_roster (answered, sessions, sent_at, expires_at) values (true, $1::jsonb, $2, '9999-01-01')
		on conflict (id) do update set answered = true, sessions = excluded.sessions, sent_at = excluded.sent_at,
			expires_at = excluded.expires_at, reason = '', retry_after = '', reason_sent_at = null`,
		string(encoded), s.now); err != nil {
		return fmt.Errorf("write the route roster: %w", err)
	}
	return nil
}

// madeIssues is what writeOtherIssues wrote of a shape: the host its sources hang under ("" for
// none) and the issues its facts say it is blocked by.
type madeIssues struct {
	host     string
	blockers []string
}

// writeIssueFacts writes the facts of the shape's issue that its row, written with its external
// links before every shape (writeNamed), and its children and asks do not hold (§5): the issues
// above it, nearest first, each in its project, or in project ANC where it is in another, with its
// own priority, repository, advances and components, the nearest its parent; its blocked_by links
// to the issues made for them; its issue.created event's payload stating its row as it now
// stands; its design gates, pull request, advances and components.
func (s *seeder) writeIssueFacts(ctx context.Context, tx pgx.Tx, shape Shape, at time.Time, made madeIssues) error {
	f := shape.Facts
	if f == nil {
		return nil
	}
	issue := *s.issues[shape.Key]
	ancestors, err := s.writeAncestors(ctx, tx, shape, at)
	if err != nil {
		return err
	}
	if len(ancestors) > 0 {
		issue.parent = &ancestors[0]
		if _, err := tx.Exec(ctx, `update issues set parent_key = $2 where key = $1`, shape.Key, ancestors[0]); err != nil {
			return fmt.Errorf("hang the issue under its ancestors: %w", err)
		}
	}
	if len(made.blockers) > 0 {
		issue.blockedBy = made.blockers
		if _, err := tx.Exec(ctx, `
			insert into issue_links (issue_key, kind, target_key, created_at)
			select $1, 'blocked_by', t, $3 from unnest($2::text[]) t`, shape.Key, made.blockers, at); err != nil {
			return fmt.Errorf("block the issue by its blockers: %w", err)
		}
	}
	payload, err := issue.payload()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update events set payload = $2::jsonb where issue_key = $1 and seq = 1 and type = 'issue.created'`,
		shape.Key, payload); err != nil {
		return fmt.Errorf("state the issue's row in its issue.created: %w", err)
	}
	if len(f.DesignGates) > 0 {
		var steps []string
		var holds []*bool
		for _, gate := range f.DesignGates {
			steps, holds = append(steps, gate.Step), append(holds, gate.Holds)
		}
		if _, err := tx.Exec(ctx, `
			insert into design_gates (issue, step, artifact_id, holds)
			select $1, g.step, gen_random_uuid()::text, g.holds from unnest($2::text[], $3::bool[]) g(step, holds)`,
			shape.Key, steps, holds); err != nil {
			return fmt.Errorf("write the issue's design gates: %w", err)
		}
	}
	if f.PullRequest != nil {
		n := s.placeholder("pull request")
		var merged *time.Time
		if *f.PullRequest == "merged" {
			merged = &at
		}
		if _, err := tx.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, state, issue_key, url, merged_at, checked_at, attribution_rule)
			values ($1, $2, $3, $4, $5, '', $6, now(), 12)`,
			fmt.Sprintf("owner-%d/repo-%d", n, n), n, fmt.Sprintf("%040x", n), *f.PullRequest, shape.Key, merged); err != nil {
			return fmt.Errorf("write the issue's pull request: %w", err)
		}
	}
	keys, projects := []string{shape.Key}, []string{shape.project()}
	advances, components := []AdvancesFacts{f.Advances.AdvancesFacts}, []*ComponentsFacts{f.Components}
	for index, ancestor := range f.Ancestors {
		project, _, _ := splitKey(ancestors[index])
		keys, projects = append(keys, ancestors[index]), append(projects, project)
		advances, components = append(advances, ancestor.Advances), append(components, ancestor.Components)
	}
	if err := s.writeAdvances(ctx, tx, keys, advances, f.Advances.Answered); err != nil {
		return err
	}
	for index, key := range keys {
		if err := s.writeComponents(ctx, tx, key, projects[index], components[index]); err != nil {
			return err
		}
	}
	return nil
}

// writeAncestors writes the issues above the shape's issue, nearest first, each in the issue's
// project or in ANC, numbered after every issue of its project, and answers their keys.
func (s *seeder) writeAncestors(ctx context.Context, tx pgx.Tx, shape Shape, at time.Time) ([]string, error) {
	ancestors := shape.Facts.Ancestors
	if len(ancestors) == 0 {
		return nil, nil
	}
	counts := map[string]int{}
	projects := make([]string, len(ancestors))
	for index, ancestor := range ancestors {
		projects[index] = ancestorProject
		if ancestor.SameProject {
			projects[index] = shape.project()
		}
		counts[projects[index]]++
	}
	next := map[string]int{}
	for _, project := range slices.Sorted(maps.Keys(counts)) {
		first, err := allocate(ctx, tx, project, counts[project])
		if err != nil {
			return nil, err
		}
		next[project] = first
	}
	keys := make([]string, len(ancestors))
	issues := make([]seedIssue, len(ancestors))
	for index, project := range projects {
		number := next[project]
		next[project]++
		keys[index] = project + "-" + strconv.Itoa(number)
		issues[index] = *s.newIssue(keys[index], at)
		issues[index].title = fmt.Sprintf("Ancestor %d of %s", index+1, shape.Key)
		if ancestors[index].Priority {
			priority := 1
			issues[index].priority = &priority
		}
		if ancestors[index].Repo {
			repo := "repo-" + strconv.Itoa(s.placeholder("repo"))
			issues[index].repo = &repo
		}
	}
	for index := range issues[:len(issues)-1] {
		issues[index].parent = &keys[index+1]
	}
	return keys, s.writeIssues(ctx, tx, issues)
}

// writeAdvances writes each level's tuples to priorities: the first Live to live nodes and the
// rest to separate gone nodes. The issue read returns the union of the live priorities, marking
// an id the issue advances itself as its own even when an ancestor also advances it.
//
// With answered set, make new live priorities until the union reaches that size, then reuse the
// earliest priorities this level has not advanced. New priorities go at the end of live, so reuse
// can walk from its beginning without visiting the new ones this level just made. answeredRefusal
// ensures enough priorities exist for every level. Without answered, reuse the lower levels'
// priorities first, preserving the old rule: the union is the largest level's live count.
func (s *seeder) writeAdvances(ctx context.Context, tx pgx.Tx, keys []string, advances []AdvancesFacts, answered *int) error {
	var issues, targets, priorities, states []string
	// live is the live priorities the levels written so far advance, in the order they were made.
	var live []string
	for index, key := range keys {
		reusedAt := 0
		for n := range advances[index].Tuples {
			alive := n < advances[index].Live
			reused := ""
			switch {
			case !alive:
			case answered == nil && n < len(live):
				reused = live[n]
			case answered != nil && len(live) >= *answered:
				reused = live[reusedAt]
				reusedAt++
			}
			if reused != "" {
				issues, targets = append(issues, key), append(targets, reused)
				continue
			}
			priority, state := "priority-"+strconv.Itoa(s.placeholder("priority")), "gone"
			if alive {
				state, live = "live", append(live, priority)
			}
			priorities, states = append(priorities, priority), append(states, state)
			issues, targets = append(issues, key), append(targets, priority)
		}
	}
	if len(issues) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'priority', p.id, 'priority', 'project', p.state, '{}', now(), $3::jsonb, 0
		from unnest($1::text[], $2::text[]) p(id, state)`, priorities, states, shapeActor); err != nil {
		return fmt.Errorf("write %d priorities: %w", len(priorities), err)
	}
	if _, err := tx.Exec(ctx, `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'issue', t.issue, 'advances', 'priority', t.priority, now(), $3::jsonb, 0, true
		from unnest($1::text[], $2::text[]) t(issue, priority)`, issues, targets, shapeActor); err != nil {
		return fmt.Errorf("write %d advances: %w", len(issues), err)
	}
	return nil
}

// architecture is the architecture source and snapshot of project's components, written for its
// first components (§5, components): a source the importer leaves, since it is disabled, and one
// snapshot.
func (s *seeder) architecture(ctx context.Context, tx pgx.Tx, project string) ([2]int64, error) {
	if held, ok := s.architectures[project]; ok {
		return held, nil
	}
	var ids [2]int64
	if err := tx.QueryRow(ctx, `
		with source as (
			insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
			values ($1, 'owner/architecture-' || lower($1), 'main', false, 0, $2::jsonb) returning id),
		snapshot as (insert into architecture_snapshots (project_key, commit, files) values ($1, 'seed', '{}') returning id)
		select (select id from source), (select id from snapshot)`, project, shapeActor).Scan(&ids[0], &ids[1]); err != nil {
		return ids, fmt.Errorf("write the architecture of %s: %w", project, err)
	}
	s.architectures[project] = ids
	return ids, nil
}

// writeComponents writes the issue's own components (§5, components), where it has them: its
// issue_components row of their mode and a reason where they give one, and its members, the first
// `known` of them components the project's architecture holds and the rest ids it holds none of.
func (s *seeder) writeComponents(ctx context.Context, tx pgx.Tx, key, project string, c *ComponentsFacts) error {
	if c == nil {
		return nil
	}
	var reason *string
	if c.Reason {
		text := fmt.Sprintf("Reason %d.", s.placeholder("components reason"))
		reason = &text
	}
	if _, err := tx.Exec(ctx, `insert into issue_components (issue_key, mode, reason) values ($1, $2, $3)`, key, c.Mode, reason); err != nil {
		return fmt.Errorf("write the components of %s: %w", key, err)
	}
	if c.Members == 0 {
		return nil
	}
	ids := make([]string, c.Members)
	for index := range ids {
		ids[index] = "comp-" + strconv.Itoa(s.placeholder("component"))
	}
	if c.Known > 0 {
		architecture, err := s.architecture(ctx, tx, project)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into components (project_key, id, title, prose, snapshot_id, source_id)
			select $1, id, 'Component ' || id, '', $3, $4 from unnest($2::text[]) id`,
			project, ids[:c.Known], architecture[1], architecture[0]); err != nil {
			return fmt.Errorf("write the components %s knows of: %w", key, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into issue_component_members (issue_key, project_key, component_id) select $1, $2, id from unnest($3::text[]) id`,
		key, project, ids); err != nil {
		return fmt.Errorf("write the component members of %s: %w", key, err)
	}
	return nil
}
