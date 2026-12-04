package askreplay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The fixture: testdata/shapes.jsonl, which packages/envoy/scripts/ask-repeat-replay-fixture.sh
// captured from a server built at the head, or the export DISPATCH_ASKREPEAT_SHAPES names; and
// beside it (<name>.fixture.json) what the capture seeded and the server's own read of every
// exported item at each cut around each of its dated changes.

// shapesPath is the export the test reads.
func shapesPath() string {
	if path := os.Getenv("DISPATCH_ASKREPEAT_SHAPES"); path != "" {
		return path
	}
	return "testdata/shapes.jsonl"
}

// fixture is the capture's sidecar.
type fixture struct {
	Project          string            `json:"project"`
	OtherProject     string            `json:"other_project"`
	StatisticsPasses []time.Time       `json:"statistics_passes"`
	Issues           map[string]string `json:"issues"`
	Asks             map[string]string `json:"asks"`
	Posts            map[string]string `json:"posts"`
	Documents        map[string]string `json:"documents"`
	ReservedWords    map[string]string `json:"reserved_words"`
	Reads            []serverRead      `json:"reads"`
}

// serverRead is the server's own read of one item at a cut, through the export's credential:
// the status, the members the answer named absent (Dispatch-As-Of-Absent), and what it gave.
type serverRead struct {
	Kind     string    `json:"kind"`
	ID       string    `json:"id"`
	Cut      time.Time `json:"cut"`
	Status   int       `json:"status"`
	Absent   []string  `json:"absent"`
	Question *string   `json:"question"`
	Options  []string  `json:"options"`
	State    *string   `json:"state"`
	Answer   *struct {
		Selected []string `json:"selected"`
		Text     *string  `json:"text"`
	} `json:"answer"`
	Body       *string `json:"body"`
	Deleted    bool    `json:"deleted"`
	Name       *string `json:"name"`
	TextStatus int     `json:"text_status"`
	Version    *int    `json:"version"`
}

func readFixture(t *testing.T) (*Corpus, fixture, string) {
	t.Helper()
	path := shapesPath()
	corpus, err := ReadCorpus(path)
	if err != nil {
		t.Fatalf("read the export %s: %v", path, err)
	}
	t.Cleanup(func() { _ = corpus.Close() })
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := os.ReadFile(strings.TrimSuffix(path, ".jsonl") + ".fixture.json")
	if err != nil {
		t.Fatalf("read the capture's sidecar of %s: %v", path, err)
	}
	var seeded fixture
	if err := json.Unmarshal(encoded, &seeded); err != nil {
		t.Fatalf("decode the capture's sidecar: %v", err)
	}
	return corpus, seeded, string(raw)
}

// eventsOf is the state events of an ask of the given type, in order.
func eventsOf(corpus *Corpus, ask, kind string) []AskEvent {
	var found []AskEvent
	for _, event := range corpus.AskEvents(ask) {
		if event.Type == kind {
			found = append(found, event)
		}
	}
	return found
}

func labels(options []Option) []string {
	names := make([]string, len(options))
	for index, option := range options {
		names[index] = option.Label
	}
	return names
}

func text(value *string) string {
	if value == nil {
		return "<nil>"
	}
	return *value
}

func number(value *int) string {
	if value == nil {
		return "<nil>"
	}
	return strconv.Itoa(*value)
}

const microsecond = time.Microsecond

// The replay reads every shape the plan's fixture list names (dispatch://INFRA-7188, plan Step 5)
// as the server that held it read it: each ask's wording, state and answer, each post's text and
// each document's name and version at every cut around each of their dated changes are the
// server's own past-time read at that cut, an unknown wording or text exactly where the server
// named it absent; and each shape reads as the plan says, before and after each dated change.
func TestAskRepeatCorpusReadsEachShape(t *testing.T) {
	corpus, seeded, raw := readFixture(t)
	end := corpus.Header.To

	t.Run("the export stops new issues, asks and posts at the end of the window", func(t *testing.T) {
		if strings.Contains(raw, "After-window fixture") {
			t.Error("the export contains the text of an item filed after the window")
		}
	})

	t.Run("every ask reads at each cut as the server read it", func(t *testing.T) {
		checked := 0
		for _, read := range seeded.Reads {
			if read.Kind != "ask" {
				continue
			}
			checked++
			at := corpus.AskAt(read.ID, read.Cut)
			if read.Status == 404 {
				if at.Exists() {
					t.Errorf("ask %s at %s: the server had no ask, the reader has %s", read.ID, read.Cut, at.Event.Type)
				}
				if ask := corpus.Asks[read.ID]; ask.Opened == nil && !read.Cut.Before(ask.CreatedAt) && corpus.WordingKnown(read.ID, read.Cut) {
					t.Errorf("ask %s at %s: made before its first remaining event, with its ask.opened gone, the reader knows its wording", read.ID, read.Cut)
				}
				continue
			}
			if read.Status != 200 || !at.Exists() {
				t.Errorf("ask %s at %s: the server answered %d, the reader has the ask: %t", read.ID, read.Cut, read.Status, at.Exists())
				continue
			}
			absent := slices.Contains(read.Absent, "/ask/question")
			if absent == at.Known {
				t.Errorf("ask %s at %s: the server named its wording absent: %t; the reader knows it: %t", read.ID, read.Cut, absent, at.Known)
			}
			if at.Known && (text(read.Question) != at.Question || !slices.Equal(read.Options, labels(at.Options))) {
				t.Errorf("ask %s at %s: the server read %q %v, the reader %q %v", read.ID, read.Cut, text(read.Question), read.Options, at.Question, labels(at.Options))
			}
			if text(read.State) != at.State {
				t.Errorf("ask %s at %s: the server read state %s, the reader %s", read.ID, read.Cut, text(read.State), at.State)
			}
			if (read.Answer == nil) != (at.Answer == nil) {
				t.Errorf("ask %s at %s: the server read answer %v, the reader %v", read.ID, read.Cut, read.Answer, at.Answer)
			} else if read.Answer != nil && (!slices.Equal(read.Answer.Selected, at.Answer.Selected) || text(read.Answer.Text) != text(at.Answer.Text)) {
				t.Errorf("ask %s at %s: the server read answer %v %s, the reader %v %s", read.ID, read.Cut,
					read.Answer.Selected, text(read.Answer.Text), at.Answer.Selected, text(at.Answer.Text))
			}
		}
		if checked == 0 {
			t.Fatal("the capture holds no read of an ask")
		}
	})

	t.Run("every post reads at each cut as the server read it", func(t *testing.T) {
		checked := 0
		for _, read := range seeded.Reads {
			if read.Kind != "comment" && read.Kind != "message" {
				continue
			}
			checked++
			at := corpus.PostAt(read.ID, read.Cut)
			if (read.Status == 200) != at.Exists {
				t.Errorf("%s %s at %s: the server answered %d, the reader has the post: %t", read.Kind, read.ID, read.Cut, read.Status, at.Exists)
				continue
			}
			if !at.Exists {
				continue
			}
			absent := slices.Contains(read.Absent, "/"+read.Kind+"/body")
			if absent == at.Known {
				t.Errorf("%s %s at %s: the server named its body absent: %t; the reader knows it: %t", read.Kind, read.ID, read.Cut, absent, at.Known)
			}
			if at.Known && text(read.Body) != at.Text {
				t.Errorf("%s %s at %s: the server read %.80q, the reader %.80q", read.Kind, read.ID, read.Cut, text(read.Body), at.Text)
			}
		}
		if checked == 0 {
			t.Fatal("the capture holds no read of a post")
		}
	})

	t.Run("every document reads at each cut as the server read it", func(t *testing.T) {
		checked := 0
		for _, read := range seeded.Reads {
			if read.Kind != "document" {
				continue
			}
			checked++
			name, made := corpus.NameAt(read.ID, read.Cut)
			if (read.Status == 200) != made {
				t.Errorf("document %s at %s: the server answered %d, the reader has the document: %t", read.ID, read.Cut, read.Status, made)
				continue
			}
			if made && text(read.Name) != name {
				t.Errorf("document %s at %s: the server read the name %s, the reader %s", read.ID, read.Cut, text(read.Name), name)
			}
			version := corpus.VersionAt(read.ID, read.Cut)
			switch {
			case read.TextStatus == 200:
				// The text route reads a version's stored text, a file's and a refused one's
				// among them: the version it names is the version at the cut, never a tied one.
				if version == nil || read.Version == nil || version.Number != *read.Version || version.Form == FormTied {
					t.Errorf("document %s at %s: the text route read version %s, the reader %+v", read.ID, read.Cut, number(read.Version), version)
				}
			case version != nil && version.Form == FormMarkdown:
				t.Errorf("document %s at %s: the text route answered %d, the reader reads Markdown version %d", read.ID, read.Cut, read.TextStatus, version.Number)
			}
		}
		if checked == 0 {
			t.Fatal("the capture holds no read of a document")
		}
	})

	t.Run("an ask whose question and options are edited before its answer", func(t *testing.T) {
		id := seeded.Asks["edited_before_answer"]
		question, options, known := corpus.OpenedWording(id)
		if !known || question != "Which wick length suits the brass lantern?" || !slices.Equal(labels(options), []string{"Short", "Long"}) {
			t.Fatalf("opened with %q %v (known %t), want the wording before the edit", question, labels(options), known)
		}
		edit, answered := eventsOf(corpus, id, "ask.edited")[0], eventsOf(corpus, id, "ask.answered")[0]
		before := corpus.AskAt(id, edit.At.Add(-microsecond))
		after := corpus.AskAt(id, edit.At)
		if before.Question != question || after.Question != "Which wick length suits the brass hall lantern?" ||
			!slices.Equal(labels(after.Options), []string{"Short", "Medium"}) {
			t.Errorf("around the edit the ask reads %q, then %q %v", before.Question, after.Question, labels(after.Options))
		}
		if corpus.IsItem(id, answered.At.Add(-microsecond)) || !corpus.IsItem(id, answered.At) {
			t.Error("the ask is an item before its answer, or none from it")
		}
		if got := corpus.AskAt(id, answered.At).Answer; got == nil || !slices.Equal(got.Selected, []string{"Medium"}) || text(got.Text) != "Medium wick for the hall lanterns." {
			t.Errorf("the answer reads %+v", got)
		}
		if edits := corpus.Asks[id].Edits; len(edits) != 1 || text(edits[0].Previous.Question) != question {
			t.Errorf("the ask's edits are %+v, want the one edit with the opening question as its previous wording", edits)
		}
	})

	t.Run("a choice-only answer", func(t *testing.T) {
		id := seeded.Asks["choice_only"]
		answered := eventsOf(corpus, id, "ask.answered")[0]
		got := corpus.AskAt(id, answered.At).Answer
		if !corpus.IsItem(id, answered.At) || got == nil || !slices.Equal(got.Selected, []string{"Yes"}) || got.Text != nil {
			t.Errorf("the choice-only answer reads %+v", got)
		}
	})

	t.Run("an answer replaced by a second", func(t *testing.T) {
		id := seeded.Asks["answer_replaced"]
		answers := eventsOf(corpus, id, "ask.answered")
		if len(answers) != 2 || len(corpus.Asks[id].Answers) != 2 {
			t.Fatalf("the ask holds %d answer events and %d answers, want 2 of each", len(answers), len(corpus.Asks[id].Answers))
		}
		first, second := corpus.AskAt(id, answers[1].At.Add(-microsecond)).Answer, corpus.AskAt(id, answers[1].At).Answer
		if first == nil || text(first.Text) != "Matte hides the scratches." || second == nil || text(second.Text) != "Gloss after all, it is easier to clean." {
			t.Errorf("around the second answer the ask holds %+v, then %+v", first, second)
		}
	})

	t.Run("the approval request and the resolved and declined asks are no items", func(t *testing.T) {
		for _, name := range []string{"approval", "resolved", "declined"} {
			id := seeded.Asks[name]
			for _, event := range corpus.AskEvents(id) {
				if corpus.IsItem(id, event.At) {
					t.Errorf("the %s ask is an item at its %s", name, event.Type)
				}
			}
			if corpus.IsItem(id, end) || corpus.IsTrial(id) && name == "approval" {
				t.Errorf("the %s ask is an item at the end, or a trial", name)
			}
		}
		if corpus.Asks[seeded.Asks["approval"]].Kind != "approval" {
			t.Error("the approval request is read as another kind")
		}
	})

	t.Run("the retracted block ask is no item from its retraction to its restoration", func(t *testing.T) {
		id := seeded.Asks["block_retracted_and_restored"]
		resolved := eventsOf(corpus, id, "ask.resolved")
		answered := eventsOf(corpus, id, "ask.answered")
		if len(resolved) != 1 || len(answered) != 2 || !answered[1].Restored {
			t.Fatalf("the ask holds %d ask.resolved and %d ask.answered, the second restored: want 1 and 2", len(resolved), len(answered))
		}
		retracted, restored := resolved[0].At, answered[1].At
		for _, at := range []time.Time{retracted.Add(-microsecond), restored} {
			if got := corpus.AskAt(id, at).Answer; !corpus.IsItem(id, at) || got == nil || text(got.Text) != "North, the wait matters more." {
				t.Errorf("at %s the ask is no item with its answer: %+v", at, got)
			}
		}
		for _, at := range []time.Time{retracted, restored.Add(-microsecond)} {
			if corpus.IsItem(id, at) {
				t.Errorf("at %s, inside its retraction, the ask is an item", at)
			}
		}
		if corpus.IsTrial(id) {
			t.Error("a block ask is a trial")
		}
	})

	t.Run("an answered ask on a project document", func(t *testing.T) {
		id := seeded.Asks["on_project_document"]
		ask := corpus.Asks[id]
		if ask.IssueKey != nil || ask.ArtifactID == nil || *ask.ArtifactID != seeded.Documents["handbook"] {
			t.Fatalf("the ask's owner is %v %v, want the project's handbook", ask.IssueKey, ask.ArtifactID)
		}
		if corpus.ProjectOf(id) != seeded.Project || !slices.Contains(corpus.AskItems(seeded.Project, end, ""), id) {
			t.Error("the answered ask on the project's document is no item of the project")
		}
	})

	t.Run("an answered ask on a parent in another project is no item of the child's trial", func(t *testing.T) {
		parent, trial := seeded.Asks["on_parent_in_other_project"], seeded.Asks["child_trial"]
		if corpus.Asks[parent] != nil || strings.Contains(raw, parent) {
			t.Error("the export holds the ask of the parent in another project")
		}
		if !corpus.IsTrial(trial) || !corpus.UnderParentInOtherProject(trial) {
			t.Errorf("the child's ask is a trial: %t, under a parent in another project: %t", corpus.IsTrial(trial), corpus.UnderParentInOtherProject(trial))
		}
		if slices.Contains(corpus.AskItems(seeded.Project, corpus.OpenedAt(trial), trial), parent) {
			t.Error("the parent's answered ask is an item of the child's trial")
		}
	})

	t.Run("a session's block ask is no trial and, answered, an item of the later route ask", func(t *testing.T) {
		block, later := seeded.Asks["session_block"], seeded.Asks["after_session_block"]
		if ask := corpus.Asks[block]; ask.BlockID == nil || ask.Author.Kind != "session" || corpus.IsTrial(block) {
			t.Errorf("the session's block ask (block %v, author %s) is a trial: %t", ask.BlockID, ask.Author.Kind, corpus.IsTrial(block))
		}
		if !corpus.IsTrial(later) || !slices.Contains(corpus.AskItems(seeded.Project, corpus.OpenedAt(later), later), block) {
			t.Error("the later route ask is no trial, or the answered block ask is no item of it")
		}
	})

	t.Run("each item reserved to its author stands in no record, and is counted", func(t *testing.T) {
		for name, words := range seeded.ReservedWords {
			for _, line := range strings.Split(words, "\n") {
				if line = strings.TrimSpace(line); line != "" && strings.Contains(raw, line) {
					t.Errorf("the export holds %q of the reserved %s", line, name)
				}
			}
		}
		for _, word := range []string{"zebrafinch", "okapi", "pangolin", "tapir", "walrus"} {
			if strings.Contains(raw, word) {
				t.Errorf("the export holds %q, a word of an item reserved to its author", word)
			}
		}
		kinds := map[string]int{}
		for _, hidden := range corpus.Hidden {
			kinds[hidden.Kind]++
		}
		want := map[string]int{"issue": 1, "ask": 1, "comment": 1, "artifact": 1, "block": 1}
		if len(corpus.Hidden) != 5 || corpus.End.Hidden != 5 || !mapsEqual(kinds, want) {
			t.Errorf("the hidden items are %v (end record %d), want the reserved issue, ask, comment, decisions.md and heading B", kinds, corpus.End.Hidden)
		}
		if corpus.Issues[seeded.Issues["reserved"]] != nil || corpus.Asks[seeded.Asks["reserved"]] != nil || corpus.Posts[seeded.Posts["reserved_comment"]] != nil {
			t.Error("the export holds a record of a reserved item")
		}
		if corpus.DecisionsDocumentAt(seeded.Issues["reserved_decisions"], end) != "" {
			t.Error("the reserved decisions.md is the decisions document of its issue in the export")
		}
		visible := seeded.Asks["visible_beside_reserved"]
		if got := corpus.AskAt(visible, end).Answer; !corpus.IsItem(visible, end) || got == nil || text(got.Text) != "Twelve feet of rope." {
			t.Errorf("the visible answer beside the reserved ask reads %+v", got)
		}
		if at := corpus.PostAt(seeded.Posts["visible_comment"], end); !at.Known || at.Text != "The visible remark about quokka gardens." {
			t.Errorf("the visible comment beside the reserved one reads %+v", at)
		}
	})

	t.Run("a visible decisions.md whose heading B is reserved holds A's words alone and C whole", func(t *testing.T) {
		document := seeded.Documents["sections"]
		versions := corpus.Versions(document)
		if len(versions) != 1 || text(versions[0].Blocks) != BlocksChecked || !versions[0].Cut || versions[0].Withheld.Hidden != 1 {
			t.Fatalf("the document's versions are %+v, want one cut of the hidden heading", versions)
		}
		items, err := corpus.DecisionItems(seeded.Project, end)
		if err != nil {
			t.Fatal(err)
		}
		var headings []string
		for _, item := range items {
			if item.Document == document {
				headings = append(headings, item.Heading)
				switch item.Heading {
				case "Alpha heading lighthouse":
					if got := item.Text(); got != "## Alpha heading lighthouse\n\nAlpha paragraph about lighthouse lenses." {
						t.Errorf("A's section reads %q", got)
					}
				case "Gamma heading lighthouse keepers":
					if got := item.Text(); got != "## Gamma heading lighthouse keepers\n\nGamma paragraph about the keepers." {
						t.Errorf("C's section reads %q", got)
					}
				}
			}
		}
		if !slices.Equal(headings, []string{"Alpha heading lighthouse", "Gamma heading lighthouse keepers"}) {
			t.Errorf("the document's items are %v, want A and C", headings)
		}
	})

	t.Run("a version an older renderer stored is replayed with its stored bytes", func(t *testing.T) {
		document := seeded.Documents["respelled"]
		versions := corpus.Versions(document)
		const stored = "Intro.\n\n\n\n:::plan_task{#a steps=\"implementer\"}\nBody of the respelled task.\n:::\n"
		markdown, err := corpus.MarkdownAt(document, end)
		if len(versions) != 1 || text(versions[0].Blocks) != BlocksChecked || versions[0].Cut || err != nil || text(markdown) != stored {
			t.Errorf("the respelled version reads %+v %q, %v", versions, text(markdown), err)
		}
	})

	t.Run("a version whose block read the text route refuses is withheld whole", func(t *testing.T) {
		document := seeded.Documents["refused"]
		versions := corpus.Versions(document)
		if len(versions) != 2 || versions[0].Form != FormRefused || text(versions[0].Refused) == "<nil>" ||
			versions[1].Form != FormMarkdown || text(versions[1].Blocks) != BlocksChecked || corpus.End.VersionsRefused != 1 {
			t.Fatalf("the versions are %+v (refused in all: %d), want version 1 withheld whole and version 2 read", versions, corpus.End.VersionsRefused)
		}
		before := versions[1].At.Add(-microsecond)
		markdown, err := corpus.MarkdownAt(document, before)
		if got := corpus.VersionAt(document, before); got == nil || got.Number != 1 || err != nil || markdown != nil {
			t.Errorf("before version 2 the document reads %+v %q, %v, want version 1 with no words", got, text(markdown), err)
		}
	})

	t.Run("a typed block of an unrecorded version is read at a recorded one, and one held nowhere else is unverified", func(t *testing.T) {
		versions := corpus.Versions(seeded.Documents["unrecorded"])
		if len(versions) != 3 {
			t.Fatalf("the document holds %d versions, want 3", len(versions))
		}
		unrecorded := versions[1]
		markdown, err := corpus.MarkdownAt(seeded.Documents["unrecorded"], unrecorded.At)
		if text(unrecorded.Blocks) != BlocksChecked || !unrecorded.Cut || unrecorded.Withheld != (Withheld{Unverified: 1}) || err != nil || markdown == nil ||
			strings.Contains(*markdown, "#gone") || !strings.Contains(*markdown, "#keep") ||
			strings.Count(*markdown, "Do the yard work.") != 1 {
			t.Errorf("the unrecorded version reads %+v %q, %v", unrecorded.Withheld, text(markdown), err)
		}
		if corpus.End.BlocksUnverified != 1 {
			t.Errorf("the export counts %d unverified blocks, want 1", corpus.End.BlocksUnverified)
		}
	})

	t.Run("of two versions sharing one time the higher is read from it on and the lower never", func(t *testing.T) {
		document := seeded.Documents["tied"]
		versions := corpus.Versions(document)
		if len(versions) != 3 || versions[1].Form != FormTied || !versions[1].At.Equal(versions[2].At) {
			t.Fatalf("the versions are %+v, want version 2 tied with 3", versions)
		}
		beforeTie := versions[2].At.Add(-microsecond)
		before, err := corpus.MarkdownAt(document, beforeTie)
		if version := corpus.VersionAt(document, beforeTie); version == nil || version.Number != 1 ||
			text(version.Blocks) != BlocksChecked || err != nil || !strings.Contains(text(before), "pelicans") {
			t.Errorf("before the tie the document reads version %+v %q, %v, want 1", version, text(before), err)
		}
		at, err := corpus.MarkdownAt(document, versions[2].At)
		if version := corpus.VersionAt(document, versions[2].At); version == nil || version.Number != 3 ||
			text(version.Blocks) != BlocksChecked || err != nil || !strings.Contains(text(at), "albatrosses") {
			t.Errorf("at the tie the document reads version %+v %q, %v, want 3", version, text(at), err)
		}
	})

	t.Run("two untyped blocks of one text with no established id are withheld and counted apart", func(t *testing.T) {
		versions := corpus.Versions(seeded.Documents["twins"])
		if len(versions) != 2 {
			t.Fatalf("the twins hold %d versions, want 2", len(versions))
		}
		first := versions[0]
		markdown, err := corpus.MarkdownAt(seeded.Documents["twins"], first.At)
		if text(first.Blocks) != BlocksChecked || !first.Cut || first.Withheld != (Withheld{Unestablished: 2}) || err != nil ||
			!strings.Contains(text(markdown), "Twins.") || strings.Contains(text(markdown), "Repeated twin sentence") ||
			corpus.End.BlocksUnestablished != 2 {
			t.Errorf("the twins' first version reads %+v %q, %v, %d withheld in all", first.Withheld, text(markdown), err, corpus.End.BlocksUnestablished)
		}
	})

	t.Run("a decisions.md renamed away is the decisions document before its rename and not after", func(t *testing.T) {
		document, issue := seeded.Documents["renamed"], seeded.Issues["renamed"]
		names := corpus.Documents[document].Names
		if len(names) != 2 || names[0].Name != "decisions.md" || names[1].Name != "archive.md" {
			t.Fatalf("the document's names are %+v", names)
		}
		if corpus.DecisionsDocumentAt(issue, names[1].At.Add(-microsecond)) != document || corpus.DecisionsDocumentAt(issue, names[1].At) != "" {
			t.Error("the renamed document is not the decisions document just before its rename, or is after it")
		}
		versions := corpus.Versions(document)
		if len(versions) != 1 || text(versions[0].Blocks) != BlocksChecked {
			t.Fatalf("the renamed document must still have its blocks checked: %+v", versions)
		}
		has := func(at time.Time) bool {
			items, err := corpus.DecisionItems(seeded.Project, at)
			if err != nil {
				t.Fatal(err)
			}
			return slices.ContainsFunc(items, func(item DecisionItem) bool { return item.Heading == "Renamed heading narwhal" })
		}
		if !has(names[1].At.Add(-microsecond)) || has(names[1].At) {
			t.Error("the renamed document's section is no item before the rename, or is one after it")
		}
	})

	t.Run("the plan contributes no words at the file pass and Markdown at the next pass", func(t *testing.T) {
		document := seeded.Documents["file_then_markdown"]
		versions := corpus.Versions(document)
		if len(versions) != 2 || versions[0].Form != FormFile || versions[1].Form != FormMarkdown ||
			text(versions[1].Blocks) != BlocksUnchecked {
			t.Fatalf("the versions are %+v, want file followed by unchecked Markdown", versions)
		}
		if file := corpus.VersionAt(document, seeded.StatisticsPasses[0]); file == nil || file.Number != 1 {
			t.Fatalf("the first pass sees version %+v, want the file", file)
		}
		if got, err := corpus.MarkdownAt(document, seeded.StatisticsPasses[0]); err != nil || got != nil {
			t.Errorf("at the first pass the file reads %q, %v, want no text", text(got), err)
		}
		for _, at := range []time.Time{versions[1].At, seeded.StatisticsPasses[1]} {
			if got, err := corpus.MarkdownAt(document, at); err != nil || !strings.Contains(text(got), "canals") {
				t.Errorf("the Markdown version at %s reads %q, %v", at, text(got), err)
			}
		}
		if strings.Contains(raw, "gondolas") {
			t.Error("the export holds a word of the file")
		}
	})

	t.Run("the handbook's superseded version cannot be read as text", func(t *testing.T) {
		document := seeded.Documents["handbook"]
		versions := corpus.Versions(document)
		if len(versions) != 2 || versions[0].Form != FormUnread || versions[1].Form != FormMarkdown ||
			text(versions[1].Blocks) != BlocksUnchecked {
			t.Fatalf("the versions are %+v, want unread followed by unchecked Markdown", versions)
		}
		if got, err := corpus.MarkdownAt(document, versions[0].At); got != nil || err == nil ||
			!strings.Contains(err.Error(), "document "+document+": version 1") {
			t.Errorf("the first version reads %q, %v, want an error naming the document and version", text(got), err)
		}
		if strings.Contains(raw, "An interim note about candles.") {
			t.Error("the export contains the text of the unread handbook version")
		}
		for _, pass := range seeded.StatisticsPasses {
			got, err := corpus.MarkdownAt(document, pass)
			if err != nil || text(got) != "# Handbook\n\nThe lamp rules of the hall.\n" {
				t.Errorf("the handbook at pass %s reads %q, %v", pass, text(got), err)
			}
		}
	})

	t.Run("the end record counts the reads omitted from the export", func(t *testing.T) {
		var read, unread, bodySkipped, historySkipped int
		for _, id := range corpus.DocumentIDs() {
			for _, version := range corpus.Versions(id) {
				switch version.Form {
				case FormMarkdown:
					read++
				case FormUnread:
					unread++
				}
			}
		}
		for _, post := range corpus.Posts {
			if post.Body == nil {
				bodySkipped++
			}
			if post.History == nil {
				historySkipped++
			}
		}
		counts := corpus.End
		if read == 0 || unread == 0 || bodySkipped == 0 || historySkipped == 0 ||
			counts.VersionsRead != read || counts.VersionsUnread != unread ||
			counts.PostsBodySkipped != bodySkipped || counts.PostsHistorySkipped != historySkipped ||
			counts.Requests <= 0 || counts.RequestMedianSeconds <= 0 {
			t.Errorf("end: %+v, want %d read and %d unread versions, %d bodies and %d histories skipped, and request measurements",
				counts, read, unread, bodySkipped, historySkipped)
		}
	})

	t.Run("an issue message edited with a body too long for its event reads whole on each side of the edit", func(t *testing.T) {
		post := corpus.Posts[seeded.Posts["edited_message"]]
		if len(post.Texts) != 3 {
			t.Fatalf("the message holds %d texts, want its creation and two edits", len(post.Texts))
		}
		long := "The draft as edited before.\n\n" + strings.Repeat("lagoon ", 2500) + "\n\n" + strings.Repeat("lagoon ", 2500)
		for index, want := range []string{"The draft as first written.", long, "The draft as edited after."} {
			if at := corpus.PostAt(post.ID, post.Texts[index].At); !at.Known || at.Text != want {
				t.Errorf("after its event %d the message reads %.60q (known %t)", index, at.Text, at.Known)
			}
		}
	})

	t.Run("a decisions.md version holding two sections of one heading gives two items", func(t *testing.T) {
		items, err := corpus.DecisionItems(seeded.Project, corpus.OpenedAt(seeded.Asks["ferry_morning"]))
		if err != nil {
			t.Fatal(err)
		}
		var ferries []DecisionItem
		for _, item := range items {
			if item.Heading == "Ferry schedule" {
				ferries = append(ferries, item)
			}
		}
		if len(ferries) != 2 || ferries[0].Occurrence != 0 || ferries[1].Occurrence != 1 ||
			!strings.Contains(ferries[0].Text(), "morning ferry") || !strings.Contains(ferries[1].Text(), "evening ferry") ||
			strings.Contains(ferries[0].Text(), "evening") {
			t.Errorf("the sections of one heading are %+v", ferries)
		}
	})

	t.Run("a decisions.md with two versions and a Replaced section", func(t *testing.T) {
		document := seeded.Documents["replaced_decisions"]
		versions := corpus.Versions(document)
		if len(versions) != 2 {
			t.Fatalf("the document holds %d versions", len(versions))
		}
		headingsAt := func(at time.Time) []string {
			items, err := corpus.DecisionItems(seeded.Project, at)
			if err != nil {
				t.Fatal(err)
			}
			var headings []string
			for _, item := range items {
				if item.Document == document {
					headings = append(headings, item.Heading)
				}
			}
			return headings
		}
		if got := headingsAt(versions[1].At.Add(-microsecond)); !slices.Equal(got, []string{"Old choice osprey"}) {
			t.Errorf("before version 2 the items are %v", got)
		}
		if got := headingsAt(versions[1].At); !slices.Equal(got, []string{"New choice heron"}) {
			t.Errorf("from version 2 the items are %v, the replaced section left out", got)
		}
		markdown, err := corpus.MarkdownAt(document, versions[1].At)
		if err != nil || markdown == nil {
			t.Fatalf("version 2 reads %q, %v", text(markdown), err)
		}
		sections, err := DecisionSections(*markdown)
		if err != nil || len(sections) != 2 || !sections[1].Replaced || sections[1].Heading != "Old choice osprey" {
			t.Errorf("version 2's sections are %+v (%v), want the replaced one read as replaced", sections, err)
		}
	})

	t.Run("an ask whose opening event is gone has an unknown opening wording", func(t *testing.T) {
		for _, name := range []string{"no_opening", "no_opening_two_edits"} {
			id := seeded.Asks[name]
			ask := corpus.Asks[id]
			if ask.Opened != nil {
				t.Fatalf("the %s ask reads an opening", name)
			}
			if _, _, known := corpus.OpenedWording(id); known || corpus.WordingKnown(id, ask.CreatedAt) {
				t.Errorf("the %s ask's opening wording is known", name)
			}
			if status := corpus.StatusOf(id); !status.NoTrial {
				t.Errorf("the %s ask, its opening wording unknown, is replayed", name)
			}
		}
		edits := eventsOf(corpus, seeded.Asks["no_opening_two_edits"], "ask.edited")
		if len(edits) != 1 || text(edits[0].Previous.Question) != "What about the owl nest now?" {
			t.Fatalf("the two-edit ask keeps edits %+v, want the second alone", edits)
		}
		if at := corpus.AskAt(seeded.Asks["no_opening_two_edits"], edits[0].At); !at.Known || at.Question != "What about the owl nest today?" {
			t.Errorf("from its remaining edit the ask reads %+v", at)
		}
	})

	t.Run("the posts whose text no record holds count and are unknown over their spans", func(t *testing.T) {
		deleted, cut := corpus.Posts[seeded.Posts["deleted_comment"]], corpus.Posts[seeded.Posts["cut_comment"]]
		if deleted == nil || cut == nil {
			t.Fatal("the export leaves out the deleted or the cut comment")
		}
		if at := corpus.PostAt(deleted.ID, deleted.Texts[1].At.Add(-microsecond)); !at.Exists || at.Known {
			t.Errorf("before its delete the deleted comment reads %+v", at)
		}
		if at := corpus.PostAt(deleted.ID, end); !at.Known || at.Text != "" {
			t.Errorf("after its delete the deleted comment reads %+v", at)
		}
		last := cut.Texts[len(cut.Texts)-1]
		if at := corpus.PostAt(cut.ID, last.At.Add(-microsecond)); !at.Exists || at.Known {
			t.Errorf("before its last edit the cut comment reads %+v", at)
		}
		if at := corpus.PostAt(cut.ID, last.At); !at.Known || at.Text != "Cut short after the pass: cormorant." {
			t.Errorf("from its last edit the cut comment reads %+v", at)
		}
		if strings.Contains(raw, "gannet") || strings.Contains(raw, "puffin") || strings.Contains(raw, "otters") {
			t.Error("the export holds a word of a body no record keeps")
		}
	})

	t.Run("each trial's statistics pass", func(t *testing.T) {
		if len(seeded.StatisticsPasses) != 4 {
			t.Fatalf("the capture crossed %d statistics passes, want 4", len(seeded.StatisticsPasses))
		}
		restored, afterRestored := seeded.Asks["restored_wording"], seeded.Asks["after_restored_wording"]
		status := corpus.StatusOf(afterRestored)
		if !status.Pass.Equal(seeded.StatisticsPasses[0]) || !status.NoTrial || !strings.Contains(status.Reason, restored) {
			t.Errorf("the trial after the restored ask: %+v, want no trial for the restored ask's wording at the pass %s", status, seeded.StatisticsPasses[0])
		}
		if corpus.WordingKnown(restored, status.Pass) || !corpus.WordingKnown(restored, corpus.OpenedAt(afterRestored)) {
			t.Error("the restored ask's wording is known at the pass inside its span, or unknown again at the trial")
		}

		unresolved := corpus.StatusOf(seeded.Asks["unresolved_trial"])
		if !unresolved.Pass.Equal(seeded.StatisticsPasses[1]) || unresolved.NoTrial || !unresolved.Unresolved ||
			!slices.Equal(unresolved.Posts, []string{seeded.Posts["cut_comment"]}) {
			t.Errorf("the trial after the cut comment's span: %+v, want unresolved through the pass %s inside it", unresolved, seeded.StatisticsPasses[1])
		}
		if at := corpus.PostAt(seeded.Posts["cut_comment"], corpus.OpenedAt(seeded.Asks["unresolved_trial"])); !at.Known {
			t.Error("the cut comment's body is unknown at the unresolved trial itself; the pass alone should make it unresolved")
		}

		resolved := corpus.StatusOf(seeded.Asks["resolved_trial"])
		if !resolved.Pass.Equal(seeded.StatisticsPasses[2]) || resolved.NoTrial || resolved.Unresolved {
			t.Errorf("the trial after the deleted comment: %+v, want a resolved trial of the pass %s", resolved, seeded.StatisticsPasses[2])
		}
		if at := corpus.PostAt(seeded.Posts["deleted_comment"], corpus.OpenedAt(seeded.Asks["resolved_trial"])); !at.Exists || at.Known {
			t.Error("the deleted comment's body is known at the resolved trial; the shape wants it unknown after the pass")
		}
	})
}

func mapsEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

// A file another version of the export wrote is read whole or not at all: the reader refuses a
// record kind or a member the format does not name, a record that lacks a member the format
// requires, and a file that does not end with the end record, naming the line.
func TestReadCorpusRefusesWhatTheFormatDoesNotName(t *testing.T) {
	const head = `{"record":"corpus","format":"f","project":"P","from":"2026-11-01T00:00:00.000000Z","to":"2026-12-01T00:00:00.000000Z"}` + "\n"
	const tail = `{"record":"end","issues":0,"asks":0,"ask_events":0,"documents":0,"versions":0,"posts":0,"hidden":0,"blocks_unverified":0,"blocks_unestablished":0,"versions_refused":0,"versions_read":0,"versions_unread":0,"posts_body_skipped":0,"posts_history_skipped":0,"requests":0,"request_median_seconds":0}` + "\n"
	for _, test := range []struct {
		name, body, want string
	}{
		{"an unknown record kind", `{"record":"note","text":"x"}` + "\n" + tail, `line 2: field record: no record kind "note"`},
		{"an unknown member", `{"record":"hidden","kind":"issue","ref":"dispatch://P-1","created_at":null,"why":"x"}` + "\n" + tail, "line 2: hidden record: field why is not in the format"},
		{"a missing member", `{"record":"hidden","kind":"issue","created_at":null}` + "\n" + tail, "line 2: hidden record: field ref is missing"},
		{"no end record", `{"record":"hidden","kind":"issue","ref":"dispatch://P-1","created_at":null}` + "\n", "line 2 with no end record"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := readCorpus(strings.NewReader(head + test.body))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("read: %v, want an error holding %q", err, test.want)
			}
		})
	}
	if corpus, err := readCorpus(strings.NewReader(head + tail)); err != nil || corpus.Header.Project != "P" {
		t.Errorf("a file of the corpus and end records reads %+v, %v", corpus, err)
	}
}

// A corpus read from its file leaves each stored version's text there, holding none of it, and
// reads it back when asked: every document reads, at the time of each of its versions, as the
// export read whole into memory reads it. A stored text whose line the file no longer holds is
// refused, naming the document and the version, rather than read as another text.
func TestReadCorpusReadsEachStoredTextBackFromItsFile(t *testing.T) {
	raw, err := os.ReadFile(shapesPath())
	if err != nil {
		t.Fatal(err)
	}
	inMemory, err := readCorpus(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "export.jsonl")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	fromFile, err := ReadCorpus(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fromFile.Close() })

	var stored []Version
	for _, id := range inMemory.DocumentIDs() {
		versions, held := inMemory.Versions(id), fromFile.Versions(id)
		if len(held) != len(versions) {
			t.Fatalf("document %s holds %d versions read from the file and %d read from memory", id, len(held), len(versions))
		}
		for index, version := range versions {
			want, wantErr := inMemory.MarkdownAt(id, version.At)
			got, gotErr := fromFile.MarkdownAt(id, version.At)
			if (got == nil) != (want == nil) || got != nil && *got != *want || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
				t.Errorf("document %s at version %d's time reads %.80q, %v from the file and %.80q, %v from memory",
					id, version.Number, text(got), gotErr, text(want), wantErr)
			}
			if version.Form == FormMarkdown && text(version.Blocks) == BlocksUnchecked {
				stored = append(stored, version)
				if held[index].Markdown != nil {
					t.Errorf("the corpus read from the file holds the text of version %d of %s, a stored version", version.Number, id)
				}
			}
		}
	}
	if len(stored) == 0 {
		t.Fatal("the export holds no stored version")
	}

	t.Run("a stored text whose line the file no longer holds is refused, naming its version", func(t *testing.T) {
		if err := os.WriteFile(path, bytes.Repeat([]byte(" "), len(raw)), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, version := range stored {
			got, err := fromFile.MarkdownAt(version.Document, version.At)
			if want := fmt.Sprintf("document %s: version %d: ", version.Document, version.Number); got != nil || err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("version %d of %s, its line blanked, reads %.80q, %v; want an error holding %q", version.Number, version.Document, text(got), err, want)
			}
		}
	})
}
