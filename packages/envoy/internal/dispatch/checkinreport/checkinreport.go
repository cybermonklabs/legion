// Package checkinreport holds a check-in report: the fields that an agent session sends, the text
// of the comment that stands for them in the check-in's thread, and the reading of that text back
// into the fields. The words stand once, in the comment's text, and Parse reads them back by the
// order of the parts, never by their heading words, so a change of the words leaves older comments
// readable. Clean makes each field safe first, so that Parse(Text(r)) is Clean(r) for every report:
// a report that cannot be read back is a fault of this package, never a refusal of the agent.
package checkinreport

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Report is what an agent session reports at a check-in.
type Report struct {
	Overall  string     `json:"overall" description:"Does the work meet the deadline: on time, late or stuck, by how much, and the main reason. Its words alone must make sense, since the Inbox shows this line without its links."`
	Finished []string   `json:"finished" nullable:"false" description:"Each thing that the person can now use or see that is new since the last check-in, one short text for each. Empty where nothing is new."`
	Doing    []string   `json:"doing" nullable:"false" description:"Each thing that is being made now, and the session's own next step, one short text for each."`
	Blocked  []Blocked  `json:"blocked" nullable:"false" description:"Each thing that stands still until a person or a system outside the team acts."`
	FromYou  []string   `json:"from_you" nullable:"false" description:"Each decision or act the session needs from the person now, with its recommendation, one short text for each. Empty where it needs nothing."`
	Tasks    []TaskLine `json:"tasks" nullable:"false" description:"One line for each task, by the task's id in the issue's plan."`
}

// Blocked is one thing that cannot go on: a task's id or other words in What, and what it waits
// for in Cause.
type Blocked struct {
	What  string `json:"what" description:"The task's id, other words, or empty where the cause says it all."`
	Cause string `json:"cause" description:"What it waits for, and who must act."`
}

// TaskLine is what works now of one task and what is left before it is done.
type TaskLine struct {
	Task string `json:"task" description:"The task's id in the issue's plan."`
	Line string `json:"line" description:"What works now and what is left before the task is done."`
}

const (
	finishedLabel = "Finished:"
	doingLabel    = "Doing:"
	blockedLabel  = "Blocked:"
	fromYouLabel  = "From you:"
	tasksLabel    = "Tasks:"
	nothing       = "nothing"
	nothingNew    = "nothing new"
	unwritten     = "-"
	afterName     = ": "
)

const taskAddress = "/tasks/default/"

// TaskLink is the address of the task id of issueKey that a report's line links to.
func TaskLink(issueKey, id string) string {
	return "dispatch://" + issueKey + taskAddress + url.PathEscape(id)
}

func taskOfLink(href string) (string, bool) {
	rest, ok := strings.CutPrefix(href, "dispatch://")
	if !ok {
		return "", false
	}
	_, escaped, ok := strings.Cut(rest, taskAddress)
	if !ok || escaped == "" {
		return "", false
	}
	id, err := url.PathUnescape(escaped)
	return id, err == nil
}

var emptyWords = map[string]bool{
	"": true, "-": true, "--": true, "?": true, "??": true, "...": true, "tbd": true, "todo": true, "n/a": true,
	"na": true, "none": true, "nothing": true, "unknown": true, "unclear": true, "x": true, "same": true, "tba": true,
}

// Empty reports whether text says nothing: only spaces, marks and words such as "none" or "tbd".
func Empty(text string) bool {
	return emptyWords[bare(text)]
}

// NeedsReader reports whether any From you item asks the reader to act now.
func (r Report) NeedsReader() bool {
	for _, item := range r.FromYou {
		first := Field(item)
		if end := strings.IndexAny(first, ".!?;:"); end >= 0 {
			first = first[:end]
		}
		if !Empty(item) && bare(first) != "nothing now" {
			return true
		}
	}
	return false
}

func bare(text string) string {
	var b strings.Builder
	gap := false
	for _, r := range text {
		if unicode.IsSpace(r) || strings.ContainsRune(".!*_`\"'", r) {
			gap = true
			continue
		}
		if gap && b.Len() > 0 {
			b.WriteByte(' ')
		}
		gap = false
		b.WriteRune(r)
	}
	return strings.ToLower(b.String())
}

// Field makes one field safe to stand in the comment: valid UTF-8, each line break, control
// character and run of spaces one space, no byte order mark, no space at either end, and "-", which
// the comment shows for an overall line or a cause that is missing, empty.
func Field(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case r == '\ufeff':
			return -1
		case unicode.IsControl(r) || unicode.IsSpace(r) || unicode.In(r, unicode.Zl, unicode.Zp):
			return ' '
		}
		return r
	}, strings.ToValidUTF8(text, string(utf8.RuneError)))
	text = strings.Join(strings.Fields(text), " ")
	if text == unwritten {
		return ""
	}
	return text
}

// Clean is the report as its comment holds it: each field made safe; no item of Finished or Doing
// and no From you that says nothing, as the words that the comment shows for an empty one do; no blocked
// item without words of its own and with a cause that says nothing, as "Blocked: nothing" is; no
// task line without a task or a line; and the lines of one task joined into one, in the order they
// came.
func Clean(r Report) Report {
	out := Report{
		Overall: Field(r.Overall), Finished: quietItems(r.Finished, nothingNew), Doing: quietItems(r.Doing, nothing),
		FromYou: quietItems(r.FromYou, nothing), Blocked: []Blocked{}, Tasks: []TaskLine{},
	}
	for _, b := range r.Blocked {
		item := Blocked{What: Field(b.What), Cause: Field(b.Cause)}
		if item.What == "" && Empty(item.Cause) {
			continue
		}
		out.Blocked = append(out.Blocked, item)
	}
	at := map[string]int{}
	for _, t := range r.Tasks {
		line := TaskLine{Task: Field(t.Task), Line: Field(t.Line)}
		if line.Task == "" || line.Line == "" {
			continue
		}
		if i, seen := at[line.Task]; seen {
			out.Tasks[i].Line += " " + line.Line
			continue
		}
		at[line.Task] = len(out.Tasks)
		out.Tasks = append(out.Tasks, line)
	}
	return out
}

func quiet(text, shown string) string {
	text = Field(text)
	if said := bare(text); emptyWords[said] || said == shown {
		return ""
	}
	return text
}

func quietItems(items []string, shown string) []string {
	out := []string{}
	for _, item := range items {
		if item = quiet(item, shown); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func or(text, shown string) string {
	if text == "" {
		return shown
	}
	return text
}

var (
	linkForm   = regexp.MustCompile(`\[([^\[\]]*)\]\(((?:https?|dispatch)://[^\s()<>"'\\\[\]]+)\)`)
	entityForm = regexp.MustCompile(`&#?[0-9A-Za-z]+;`)
)

type link struct {
	start, end  int
	words, href string
}

func links(text string) []link {
	var found []link
	for _, at := range linkForm.FindAllStringSubmatchIndex(text, -1) {
		l := link{start: at[0], end: at[1], words: text[at[2]:at[3]], href: text[at[4]:at[5]]}
		if strings.HasPrefix(l.href, "dispatch://") && strings.Contains(l.href, taskAddress) || strings.TrimSpace(l.words) == "" ||
			entityForm.MatchString(l.href) || autolinked(l.words, l.href) || !alone(text, l.start, l.end) {
			continue
		}
		found = append(found, l)
	}
	return found
}

func alone(text string, start, end int) bool {
	// The page reads an address or a link that touches a link into one with it.
	before, _ := strings.CutSuffix(text[:start], "(")
	if before != "" && !strings.HasSuffix(before, " ") {
		return false
	}
	return end == len(text) || strings.ContainsRune(" .,;:!?)", rune(text[end]))
}

func autolinked(words, href string) bool {
	return href == words || href == "mailto:"+words || href == "http://"+words
}

// Words is what the page shows of a field: its text after Field, with each link (see Text) as its
// words alone. A place that shows no links, such as the Inbox's row of an overall line, shows it.
func Words(text string) string {
	text = Field(text)
	var b strings.Builder
	at := 0
	for _, l := range links(text) {
		b.WriteString(text[at:l.start])
		b.WriteString(l.words)
		at = l.end
	}
	b.WriteString(text[at:])
	return b.String()
}

func escapeLinked(text string) string {
	var b strings.Builder
	at := 0
	for _, l := range links(text) {
		b.WriteString(escape(text[at:l.start]))
		b.WriteString("[" + escape(l.words) + "](" + l.href + ")")
		at = l.end
	}
	b.WriteString(escape(text[at:]))
	return b.String()
}

func escape(text string) string {
	var b strings.Builder
	digits := true
	for i, r := range text {
		if r >= utf8.RuneSelf {
			digits = false
			b.WriteRune(r)
			continue
		}
		c := byte(r)
		var escaped bool
		switch c {
		case '\\', '`', '*', '_', '~', '[', ']', '<', '@', '^':
			escaped = true
		case '&':
			escaped = i+1 < len(text) && (text[i+1] == '#' || isAlphanumeric(text[i+1]))
		case ':':
			escaped = i == 0 || strings.HasPrefix(text[i+1:], "/")
		case '.':
			escaped = digits && i > 0 || i >= 3 && strings.EqualFold(text[i-3:i], "www")
		case ')':
			escaped = digits && i > 0
		case '-', '+', '=', '#', '>', '|':
			escaped = i == 0
		}
		digits = digits && c >= '0' && c <= '9'
		if escaped {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return b.String()
}

func isAlphanumeric(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// Text writes the comment of report r on issue issueKey, after Clean: the overall line, then
// Finished and Doing, Blocked with a list of its items, From you, and under the label Tasks a list
// with a line for each task that starts with the link to its task. Finished, Doing and From you
// each show their one item after their label, or a list of two or more under it; the label of the
// task lines keeps them apart from a list of From you. names gives the name a task's link shows,
// where it knows the task; a blocked item whose What is a task it knows starts with that task's link too. A link
// [words](address) in a field, with an http, https or dispatch address, is a link in the comment
// where it stands alone (Words); any other text shows as it was written.
func Text(issueKey string, r Report, names map[string]string) string {
	r = Clean(r)
	taskLink := func(id string) string {
		name := Field(names[id])
		if name == "" {
			name = id
		}
		return "[" + escape(name) + "](" + TaskLink(issueKey, id) + ")"
	}
	labelled := func(label, value string) string {
		return "**" + label + "** " + escapeLinked(value)
	}
	listed := func(label string, items []string, shown string) []string {
		switch len(items) {
		case 0:
			return []string{labelled(label, shown)}
		case 1:
			return []string{labelled(label, items[0])}
		}
		lines := make([]string, 0, len(items))
		for _, item := range items {
			lines = append(lines, "- "+escapeLinked(item))
		}
		return []string{"**" + label + "**", strings.Join(lines, "\n")}
	}
	parts := []string{escapeLinked(or(r.Overall, unwritten))}
	parts = append(parts, listed(finishedLabel, r.Finished, nothingNew)...)
	parts = append(parts, listed(doingLabel, r.Doing, nothing)...)
	if len(r.Blocked) == 0 {
		parts = append(parts, labelled(blockedLabel, nothing))
	} else {
		items := make([]string, 0, len(r.Blocked))
		for _, b := range r.Blocked {
			cause := afterName + escapeLinked(or(b.Cause, unwritten))
			switch _, task := names[b.What]; {
			case b.What == "":
				items = append(items, "- "+escapeLinked(b.Cause))
			case task:
				items = append(items, "- "+taskLink(b.What)+cause)
			default:
				items = append(items, "- **"+escape(b.What)+"**"+cause)
			}
		}
		parts = append(parts, "**"+blockedLabel+"**", strings.Join(items, "\n"))
	}
	parts = append(parts, listed(fromYouLabel, r.FromYou, nothing)...)
	if len(r.Tasks) > 0 {
		parts = append(parts, "**"+tasksLabel+"**")
		items := make([]string, 0, len(r.Tasks))
		for _, t := range r.Tasks {
			items = append(items, "- "+taskLink(t.Task)+afterName+escapeLinked(t.Line))
		}
		parts = append(parts, strings.Join(items, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

// ErrNotAReport is the error of Parse for a text that Text did not write.
var ErrNotAReport = errors.New("not the text of a check-in report")

// Parse reads the fields back from the text of a report's comment, by the order of its parts:
// the overall line, Finished and Doing, each with its list where its label stands alone, Blocked
// and its list, From you as Finished is, and the list of task lines after its label.
// It takes each field's value from after its label and never reads the label's words, and it
// takes a task's id from the link that starts its line. It returns the report cleaned, so
// Parse(Text(k, r, n)) is Clean(r).
func Parse(text string) (Report, error) {
	doc, err := pmdoc.Parse(text)
	if err != nil {
		return Report{}, fmt.Errorf("%w: %w", ErrNotAReport, err)
	}
	parts := &reader{blocks: doc.Children}
	r := Report{Finished: []string{}, Doing: []string{}, Blocked: []Blocked{}, Tasks: []TaskLine{}}
	overall, err := parts.paragraph()
	if err == nil {
		r.Overall, err = plain(overall)
	}
	if err == nil {
		r.Finished, err = parts.items()
	}
	if err == nil {
		r.Doing, err = parts.items()
	}
	if err == nil {
		err = parts.blocked(&r)
	}
	if err == nil {
		r.FromYou, err = parts.items()
	}
	if err == nil && len(parts.blocks) > 0 && !parts.list() {
		var said string
		if said, err = parts.labelled(); err == nil && (strings.TrimSpace(said) != "" || !parts.list()) {
			err = fmt.Errorf("%w: a part after From you that is not the label of the task lines over their list", ErrNotAReport)
		}
	}
	if err == nil && parts.list() {
		r.Tasks, err = readItems(parts.next(), taskItem)
	}
	if err == nil && len(parts.blocks) > 0 {
		err = fmt.Errorf("%w: a %s after the task lines", ErrNotAReport, parts.blocks[0].Type)
	}
	if err != nil {
		return Report{}, err
	}
	return Clean(r), nil
}

type reader struct{ blocks []*pmdoc.Node }

func (p *reader) next() *pmdoc.Node {
	block := p.blocks[0]
	p.blocks = p.blocks[1:]
	return block
}

func (p *reader) list() bool {
	return len(p.blocks) > 0 && p.blocks[0].Type == "bullet_list"
}

func (p *reader) paragraph() ([]*pmdoc.Node, error) {
	if len(p.blocks) == 0 {
		return nil, fmt.Errorf("%w: it ends before all its parts", ErrNotAReport)
	}
	if block := p.next(); block.Type != "paragraph" {
		return nil, fmt.Errorf("%w: a %s where a paragraph stands", ErrNotAReport, block.Type)
	} else {
		return block.Children, nil
	}
}

func (p *reader) labelled() (string, error) {
	inline, err := p.paragraph()
	if err != nil {
		return "", err
	}
	label, rest := leading(inline, func(n *pmdoc.Node) bool { return pmdoc.HasMark(n, "strong") })
	if len(label) == 0 {
		return "", fmt.Errorf("%w: a part has no label", ErrNotAReport)
	}
	value, err := plain(rest)
	if err != nil {
		return "", err
	}
	return value, nil
}

// items reads a part that holds its one item after its label, or its list under a label that
// stands alone.
func (p *reader) items() ([]string, error) {
	value, err := p.labelled()
	if err != nil || value != "" || !p.list() {
		return []string{value}, err
	}
	return readItems(p.next(), plain)
}

// blocked reads Blocked: its label alone over its list, or its label and the word nothing.
func (p *reader) blocked(r *Report) error {
	said, err := p.labelled()
	said = strings.TrimSpace(said)
	switch {
	case err != nil:
		return err
	case said == "" && p.list():
		r.Blocked, err = readItems(p.next(), blockedItem)
		return err
	case said == nothing && !p.list():
		return nil
	}
	return fmt.Errorf("%w: Blocked holds neither its list nor %q alone", ErrNotAReport, nothing)
}

func readItems[T any](list *pmdoc.Node, read func([]*pmdoc.Node) (T, error)) ([]T, error) {
	out := make([]T, 0, len(list.Children))
	for _, item := range list.Children {
		if len(item.Children) != 1 || item.Children[0].Type != "paragraph" {
			return nil, fmt.Errorf("%w: a list item is not one paragraph", ErrNotAReport)
		}
		value, err := read(item.Children[0].Children)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}

func blockedItem(inline []*pmdoc.Node) (Blocked, error) {
	if id, rest, ok := taskLinked(inline); ok {
		cause, err := afterTheName(rest)
		return Blocked{What: id, Cause: cause}, err
	}
	if what, rest := leading(inline, func(n *pmdoc.Node) bool { return pmdoc.HasMark(n, "strong") }); len(what) > 0 {
		name, err := plainWith(what, "strong")
		if err != nil {
			return Blocked{}, err
		}
		cause, err := afterTheName(rest)
		return Blocked{What: name, Cause: cause}, err
	}
	cause, err := plain(inline)
	return Blocked{Cause: cause}, err
}

func taskItem(inline []*pmdoc.Node) (TaskLine, error) {
	id, rest, ok := taskLinked(inline)
	if !ok {
		return TaskLine{}, fmt.Errorf("%w: a task line does not start with the link to its task", ErrNotAReport)
	}
	line, err := afterTheName(rest)
	return TaskLine{Task: id, Line: line}, err
}

func taskLinked(inline []*pmdoc.Node) (string, []*pmdoc.Node, bool) {
	if len(inline) == 0 {
		return "", nil, false
	}
	href, ok := hrefOf(inline[0])
	if !ok {
		return "", nil, false
	}
	id, ok := taskOfLink(href)
	if !ok {
		return "", nil, false
	}
	_, rest := leading(inline, func(n *pmdoc.Node) bool {
		other, linked := hrefOf(n)
		return linked && other == href
	})
	return id, rest, true
}

func hrefOf(n *pmdoc.Node) (string, bool) {
	for _, mark := range n.Marks {
		if attrs, ok := mark.Attrs.Core.(pmdoc.LinkAttrs); ok && mark.Type == "link" {
			return attrs.Href.Get()
		}
	}
	return "", false
}

func afterTheName(rest []*pmdoc.Node) (string, error) {
	text, err := plain(rest)
	if err != nil {
		return "", err
	}
	value, ok := strings.CutPrefix(text, afterName)
	if !ok {
		return "", fmt.Errorf("%w: a name is not followed by %q", ErrNotAReport, afterName)
	}
	return value, nil
}

func leading(inline []*pmdoc.Node, in func(*pmdoc.Node) bool) (head, rest []*pmdoc.Node) {
	i := 0
	for i < len(inline) && in(inline[i]) {
		i++
	}
	return inline[:i], inline[i:]
}

func plain(inline []*pmdoc.Node) (string, error) {
	return plainWith(inline, "")
}

func plainWith(inline []*pmdoc.Node, allowed string) (string, error) {
	var b strings.Builder
	for _, n := range inline {
		if n.Type != "text" {
			return "", fmt.Errorf("%w: a %s inside a field", ErrNotAReport, n.Type)
		}
		for _, mark := range n.Marks {
			if mark.Type != allowed && mark.Type != "link" {
				return "", fmt.Errorf("%w: a %s mark inside a field", ErrNotAReport, mark.Type)
			}
		}
		href, linked := hrefOf(n)
		if !linked || autolinked(n.Text, href) {
			b.WriteString(n.Text)
			continue
		}
		written := "[" + n.Text + "](" + href + ")"
		if kept := links(written); len(kept) != 1 || kept[0].end != len(written) {
			return "", fmt.Errorf("%w: a link to %q that a field does not keep", ErrNotAReport, href)
		}
		b.WriteString(written)
	}
	return b.String(), nil
}
