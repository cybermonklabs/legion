package askreplay

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// Corpus is one export read whole, with its records indexed by the item they are about. A corpus
// read from a file (ReadCorpus) leaves the text of each stored version in that file and keeps it
// open to read the text back when asked (MarkdownAt): Close it once done.
type Corpus struct {
	Header    CorpusRecord
	End       End
	Issues    map[string]*Issue
	Asks      map[string]*Ask
	Documents map[string]*Document
	Posts     map[string]*Post
	Hidden    []Hidden

	// askEvents holds each ask's state events in the order of its owner's log, and versions each
	// document's versions in the order of their numbers.
	askEvents map[string][]AskEvent
	versions  map[string][]versionRecord
	// askOrder, documentOrder and postOrder are the ids in the order the export wrote them.
	askOrder      []string
	documentOrder []string
	postOrder     []string
	// file is the export ReadCorpus read, which holds the stored versions' texts; nil for a corpus
	// read from a reader, which holds every text itself.
	file *os.File
}

// versionRecord is a version record and, for a stored version whose text a corpus read from a
// file leaves there (form markdown, blocks unchecked), the line of the file that holds the record:
// length bytes from offset. length is 0 where Markdown holds the text.
type versionRecord struct {
	Version
	offset int64
	length int
}

// required are the members each record kind must hold with a value other than null. Every other
// member must be present and may be null.
var required = map[string][]string{
	recordCorpus:   {"format", "project", "from", "to"},
	recordIssue:    {"key", "project", "created_at", "titles", "parents"},
	recordAsk:      {"id", "project", "author", "kind", "created_at", "row", "edits", "answers"},
	recordAskEvent: {"ask", "seq", "type", "at", "restored"},
	recordDocument: {"id", "project", "slug", "kind", "created_at", "names"},
	recordVersion:  {"document", "number", "at", "form", "cut", "withheld"},
	recordPost:     {"kind", "id", "project", "created_at", "events"},
	recordHidden:   {"kind", "ref"},
	recordEnd: {"issues", "asks", "ask_events", "documents", "versions", "posts", "hidden",
		"blocks_unverified", "blocks_unestablished", "versions_refused", "versions_read", "versions_unread",
		"posts_body_skipped", "posts_history_skipped", "requests", "request_median_seconds"},
}

// ReadCorpus reads the export at path. It refuses a record of a kind or with a member the format
// does not name (records.go), a record that lacks a member or holds null where the format
// requires a value, and a file that does not open with the corpus record and close with the end
// record, naming the line.
//
// It holds in memory the text of each version whose blocks were checked, the decisions documents
// the replay reads at every trial. The text of a stored version, which the replay reads once, at
// a statistics pass, is most of an export and more than memory holds: it stays in the file, which
// the corpus keeps open until Close.
func ReadCorpus(path string) (*Corpus, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	corpus, err := readExport(file, file)
	if err != nil {
		file.Close()
		return nil, err
	}
	return corpus, nil
}

// readCorpus reads an export from input, holding every text of it in memory.
func readCorpus(input io.Reader) (*Corpus, error) { return readExport(input, nil) }

// readExport reads an export from input. Where file is the file input reads, the corpus keeps it
// and leaves each stored version's text in it.
func readExport(input io.Reader, file *os.File) (*Corpus, error) {
	corpus := &Corpus{
		Issues: map[string]*Issue{}, Asks: map[string]*Ask{}, Documents: map[string]*Document{},
		Posts: map[string]*Post{}, askEvents: map[string][]AskEvent{}, versions: map[string][]versionRecord{},
		file: file,
	}
	reader := bufio.NewReader(input)
	line, ended, offset := 0, false, int64(0)
	for {
		text, err := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(text)) > 0 {
			line++
			if ended {
				return nil, fmt.Errorf("line %d: a record after the end record", line)
			}
			kind, err := corpus.add(text, line, offset)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", line, err)
			}
			ended = kind == recordEnd
		}
		offset += int64(len(text))
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if line == 0 {
		return nil, errors.New("the export is empty")
	}
	if !ended {
		return nil, fmt.Errorf("the export ends at line %d with no end record: it was cut short", line)
	}
	for id := range corpus.askEvents {
		if corpus.Asks[id] == nil {
			return nil, fmt.Errorf("ask %s has events and no ask record", id)
		}
	}
	for id, versions := range corpus.versions {
		if corpus.Documents[id] == nil {
			return nil, fmt.Errorf("document %s has versions and no document record", id)
		}
		slices.SortFunc(versions, func(a, b versionRecord) int { return a.Number - b.Number })
	}
	for _, ask := range corpus.Asks {
		if ask.IssueKey != nil && corpus.Issues[*ask.IssueKey] == nil {
			return nil, fmt.Errorf("ask %s: field issue_key names %s, which no issue record holds", ask.ID, *ask.IssueKey)
		}
	}
	return corpus, nil
}

// add reads one record into the corpus and answers its kind. offset is where its line starts in
// the export.
func (c *Corpus) add(text []byte, line int, offset int64) (string, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(text, &members); err != nil {
		return "", fmt.Errorf("not a JSON object: %w", err)
	}
	var kind string
	if err := json.Unmarshal(members["record"], &kind); err != nil || kind == "" {
		return "", errors.New("field record: no record kind")
	}
	needs, known := required[kind]
	if !known {
		return "", fmt.Errorf("field record: no record kind %q in the format", kind)
	}
	if line == 1 && kind != recordCorpus {
		return "", fmt.Errorf("the first record is %q, not the corpus record", kind)
	}
	if line > 1 && kind == recordCorpus {
		return "", errors.New("a second corpus record")
	}
	for _, member := range needs {
		if value, held := members[member]; !held || string(bytes.TrimSpace(value)) == "null" {
			return "", fmt.Errorf("%s record: field %s is missing", kind, member)
		}
	}
	// The record's own members are the format's, and each must be one it names; a value inside
	// one (an answer, a wording, a resolution) is Dispatch's own shape, read for the members the
	// replay needs.
	decode := func(into any) error {
		names := memberNames(into)
		for member := range members {
			if !names[member] {
				return fmt.Errorf("%s record: field %s is not in the format", kind, member)
			}
		}
		if err := json.Unmarshal(text, into); err != nil {
			return fmt.Errorf("%s record: %w", kind, err)
		}
		return nil
	}
	switch kind {
	case recordCorpus:
		return kind, decode(&c.Header)
	case recordEnd:
		return kind, decode(&c.End)
	case recordIssue:
		var issue Issue
		if err := decode(&issue); err != nil {
			return kind, err
		}
		if len(issue.Titles) == 0 {
			return kind, fmt.Errorf("issue %s: field titles is empty", issue.Key)
		}
		c.Issues[issue.Key] = &issue
	case recordAsk:
		var ask Ask
		if err := decode(&ask); err != nil {
			return kind, err
		}
		if ask.Row.Question == nil {
			return kind, fmt.Errorf("ask %s: field row.question is missing", ask.ID)
		}
		c.Asks[ask.ID] = &ask
		c.askOrder = append(c.askOrder, ask.ID)
	case recordAskEvent:
		var event AskEvent
		if err := decode(&event); err != nil {
			return kind, err
		}
		if !slices.Contains(asof.AskStateTypes(), event.Type) {
			return kind, fmt.Errorf("ask %s: field type %q is no state event of an ask (asof.AskStateTypes)", event.Ask, event.Type)
		}
		events := c.askEvents[event.Ask]
		if len(events) > 0 && events[len(events)-1].Seq >= event.Seq {
			return kind, fmt.Errorf("ask %s: field seq %d does not follow %d", event.Ask, event.Seq, events[len(events)-1].Seq)
		}
		c.askEvents[event.Ask] = append(events, event)
	case recordDocument:
		var document Document
		if err := decode(&document); err != nil {
			return kind, err
		}
		if len(document.Names) == 0 {
			return kind, fmt.Errorf("document %s: field names is empty", document.ID)
		}
		c.Documents[document.ID] = &document
		c.documentOrder = append(c.documentOrder, document.ID)
	case recordVersion:
		var version Version
		if err := decode(&version); err != nil {
			return kind, err
		}
		if version.Form != FormMarkdown && (version.Markdown != nil || version.Blocks != nil || version.Cut || version.Withheld != (Withheld{})) {
			return kind, fmt.Errorf("version %d of %s: field markdown, blocks, cut or withheld is set on a version of form %s", version.Number, version.Document, version.Form)
		}
		switch version.Form {
		case FormMarkdown:
			if version.Markdown == nil {
				return kind, fmt.Errorf("version %d of %s: field markdown is missing", version.Number, version.Document)
			}
			switch {
			case version.Blocks == nil:
				return kind, fmt.Errorf("version %d of %s: field blocks is missing", version.Number, version.Document)
			case *version.Blocks != BlocksChecked && *version.Blocks != BlocksUnchecked:
				return kind, fmt.Errorf("version %d of %s: field blocks %q is neither %s nor %s", version.Number, version.Document, *version.Blocks, BlocksChecked, BlocksUnchecked)
			case *version.Blocks == BlocksUnchecked && (version.Cut || version.Withheld != Withheld{}):
				return kind, fmt.Errorf("version %d of %s: field cut or withheld says a block was withheld from a version whose blocks were not checked", version.Number, version.Document)
			}
		case FormFile, FormTied, FormUnread:
		case FormRefused:
			if version.Refused == nil {
				return kind, fmt.Errorf("version %d of %s: field refused is missing", version.Number, version.Document)
			}
		default:
			return kind, fmt.Errorf("version %d of %s: field form %q is no form of the format", version.Number, version.Document, version.Form)
		}
		record := versionRecord{Version: version}
		if c.file != nil && version.Form == FormMarkdown && *version.Blocks == BlocksUnchecked {
			record.Markdown, record.offset, record.length = nil, offset, len(text)
		}
		c.versions[version.Document] = append(c.versions[version.Document], record)
	case recordPost:
		var post Post
		if err := decode(&post); err != nil {
			return kind, err
		}
		texts, err := postTexts(&post)
		if err != nil {
			return kind, fmt.Errorf("post %s: %w", post.ID, err)
		}
		post.Texts = texts
		c.Posts[post.ID] = &post
		c.postOrder = append(c.postOrder, post.ID)
	case recordHidden:
		var hidden Hidden
		if err := decode(&hidden); err != nil {
			return kind, err
		}
		c.Hidden = append(c.Hidden, hidden)
	}
	return kind, nil
}

// memberNames is the JSON member names of the record struct record points to.
func memberNames(record any) map[string]bool {
	names := map[string]bool{}
	kind := reflect.TypeOf(record).Elem()
	for index := range kind.NumField() {
		if name, _, _ := strings.Cut(kind.Field(index).Tag.Get("json"), ","); name != "" && name != "-" {
			names[name] = true
		}
	}
	return names
}

// AskEvents is the state events of the ask id, in the order of its owner's log.
func (c *Corpus) AskEvents(id string) []AskEvent { return c.askEvents[id] }

// Versions is every version of the document id, in the order of their numbers. A stored version
// of a corpus read from a file holds no text: MarkdownAt reads it.
func (c *Corpus) Versions(id string) []Version {
	records := c.versions[id]
	versions := make([]Version, len(records))
	for index := range records {
		versions[index] = records[index].Version
	}
	return versions
}

// AskIDs, DocumentIDs and PostIDs are the ids of the items in the order the export wrote them.
func (c *Corpus) AskIDs() []string      { return slices.Clone(c.askOrder) }
func (c *Corpus) DocumentIDs() []string { return slices.Clone(c.documentOrder) }
func (c *Corpus) PostIDs() []string     { return slices.Clone(c.postOrder) }

// InWindow reports whether t is in the replay's window: from inclusive, to exclusive.
func (c *Corpus) InWindow(t time.Time) bool {
	return !t.Before(c.Header.From) && t.Before(c.Header.To)
}

// storedMarkdown reads the text of a stored version back from the line of the export that holds
// its record, and keeps none of it. It refuses a line that no longer holds that version, as when
// the file was written again after the read.
func (c *Corpus) storedMarkdown(version *versionRecord) (*string, error) {
	line := make([]byte, version.length)
	if _, err := c.file.ReadAt(line, version.offset); err != nil {
		return nil, fmt.Errorf("document %s: version %d: read its record back from %s: %w", version.Document, version.Number, c.file.Name(), err)
	}
	var stored Version
	err := json.Unmarshal(line, &stored)
	if err == nil && (stored.Record != recordVersion || stored.Document != version.Document || stored.Number != version.Number ||
		stored.Form != FormMarkdown || stored.Markdown == nil) {
		err = errors.New("the line holds another record")
	}
	if err != nil {
		return nil, fmt.Errorf("document %s: version %d: %s no longer holds its record at byte %d: %w", version.Document, version.Number, c.file.Name(), version.offset, err)
	}
	return stored.Markdown, nil
}

// Close closes the export a corpus read from a file keeps open, after which a stored version's
// text can no longer be read.
func (c *Corpus) Close() error {
	if c.file == nil {
		return nil
	}
	return c.file.Close()
}
