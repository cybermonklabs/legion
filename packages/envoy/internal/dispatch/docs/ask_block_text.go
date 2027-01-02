package docs

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type AskBlockText struct {
	Question           string
	Options            []model.AskOption
	Multiple           bool
	Urgency            string
	SeveralOptionLists bool
	Rewrite            *SavedBlockRewrite
}

type SavedBlockRewrite struct {
	Original, Left AskBlockWords
	Receipt        model.BlockRewriteReceipt
}

// ErrAskBlockChanged refuses an edit of a block that no longer asks what the edit read (AskBlockEdit.Read).
var ErrAskBlockChanged = errors.New("the decision block no longer asks the words that the edit read")

type AskBlockEdit struct {
	Question         *string
	Options          *[]model.AskOption
	Multiple         *bool
	Urgency          *string
	QuestionMarkdown bool
	RewriteStarted   time.Time
	Read             *AskBlockWords
	rowText          bool
}

func (edit AskBlockEdit) lines() lineWriter {
	if edit.rowText {
		return inlineWithHardBreaks
	}
	return inlineWithCode
}

type ErrAskBlockUnrepresentable struct {
	Field  string
	Reason string
}

func (e *ErrAskBlockUnrepresentable) Error() string {
	return fmt.Sprintf("%s: %s", e.Field, e.Reason)
}

// precondition carries the count of deletes the caller made the edit at
// (model.EditPrecondition.DeleteCount), and an edit made at another count than the document's is
// refused (withCallerContent, forkLive). Its content tokens are not read.
func (s *Service) SetAskBlockText(
	ctx context.Context,
	artifactID, blockID string,
	edit AskBlockEdit,
	actor model.Actor,
	precondition *model.EditPrecondition,
) (AskBlockText, error) {
	ctx = withCallerContent(ctx, s.safeDeleteHooks, precondition)
	var stored *AskBlockText
	var options liveWriteOptions
	if !edit.RewriteStarted.IsZero() {
		options.readSaved = func(snapshot *crdt.Snapshot, saved pmdoc.ValidDocument, changed bool) error {
			block, err := askBlockOf(saved.Node(), blockID)
			if err != nil {
				return err
			}
			markdown, err := questionMarkdownOf(block.node)
			if err != nil {
				return err
			}
			if stored.Rewrite.Left, err = askBlockWords(block, func() (string, error) { return renderTree(saved.Node()) }); err != nil {
				return err
			}
			stored.Rewrite.Receipt = model.BlockRewriteReceipt{
				BlockID: blockID, RunAt: edit.RewriteStarted.UTC(), Saved: markdown, Unchanged: !changed,
				Snapshot: base64.StdEncoding.EncodeToString(crdt.EncodeSnapshot(snapshot)),
			}
			return nil
		}
	}
	err := s.applyLiveOperation(ctx, artifactID, actor, options, func(doc *crdt.Doc, current pmdoc.ValidDocument, previous func() (*pmdoc.RenderedDocument, error), transact func(func(*crdt.Transaction))) error {
		valid, err := startTree(current, doc)
		if err != nil {
			return err
		}
		tree := valid.Node()
		block, emptyQuestion, err := askBlockToEdit(tree, blockID)
		if err != nil {
			return err
		}
		var before AskBlockWords
		if edit.Read != nil || options.readSaved != nil {
			if before, err = askBlockWords(block, func() (string, error) {
				rendered, err := previous()
				if err != nil {
					return "", err
				}
				return rendered.Markdown, nil
			}); err != nil {
				return err
			}
		}
		if edit.Read != nil && !before.asks(*edit.Read) {
			return ErrAskBlockChanged
		}
		if emptyQuestion {
			if err := refuseEmptyQuestionEdit(block, edit); err != nil {
				return err
			}
		} else if err := refuseAskContentEdit(tree, block); err != nil {
			return err
		}
		want := AskBlockText{
			Question:           block.question,
			Options:            block.options,
			Multiple:           block.multiple,
			Urgency:            block.urgency,
			SeveralOptionLists: len(askBlockLists(block.node)) > 1,
		}
		if options.readSaved != nil {
			if before.Markdown, err = questionMarkdownOf(block.node); err != nil {
				return err
			}
			want.Rewrite = &SavedBlockRewrite{Original: before}
		}
		var attributes pmdoc.BlockValues
		patch := pmdoc.AskOfValues(&attributes)
		if edit.Multiple != nil {
			want.Multiple = *edit.Multiple
			patch.SetMultiple(*edit.Multiple)
		}
		if edit.Urgency != nil {
			want.Urgency = *edit.Urgency
			patch.SetUrgency(pmdoc.AskUrgency(*edit.Urgency))
		}
		written := withoutUnchanged(block, edit)
		if written.Question != nil && !edit.QuestionMarkdown {
			want.Question = normalizeAskQuestion(codeText(*edit.Question))
		}
		if written.Options != nil {
			want.Options = optionsRead(optionListOf(askBlockLists(block.node)), normalizeAskOptions(*edit.Options))
		}

		wroteBody := askBlockBodyChanges(block, edit)
		var next *pmdoc.Node
		if wroteBody {
			if err := refuseLostOptionWords(block, edit); err != nil {
				return err
			}
			children, err := askBlockChildren(block, edit, pmdoc.NewWriteBudget())
			if err != nil {
				return err
			}
			if edit.QuestionMarkdown {
				if err := refuseDroppedInlines(block.node, &pmdoc.Node{Type: block.node.Type, Children: children}); err != nil {
					return err
				}
			}
			next, err = pmdoc.SetBlockBody(tree, blockID, children, attributes)
			if err != nil {
				return err
			}
			if edit.QuestionMarkdown && edit.Question != nil {
				written, err := askBlockOf(next, blockID)
				if err != nil {
					return err
				}
				want.Question = written.question
			}
		} else {
			next, err = pmdoc.SetBlockAttributes(tree, blockID, attributes)
			if err != nil {
				return err
			}
		}
		if err := verifyAskBlockRoundTrip(next, blockID, want, wroteBody); err != nil {
			return err
		}
		stored = &want
		if next.EqualWithBlockIDs(tree) {
			return nil
		}
		fragment := doc.GetXmlFragment(fragmentName)
		var updateErr error
		transact(func(transaction *crdt.Transaction) {
			updateErr = pmdoc.Update(transaction, fragment, next)
		})
		return updateErr
	})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		var unrepresentable *ErrAskBlockUnrepresentable
		if errors.As(err, &unrepresentable) {
			return AskBlockText{}, err
		}
		return AskBlockText{}, wrapUnlessTooLarge(err, "write ask block text")
	}
	if stored == nil {
		return AskBlockText{}, fmt.Errorf("ask block %q was never read", blockID)
	}
	if errors.Is(err, websocket.ErrNoChanges) {
		ledger := ledgerFrom(ctx)
		write := ledger.liveWriteFor(artifactID)
		if write == nil {
			return AskBlockText{}, fmt.Errorf("unchanged ask block %q has no live document write", blockID)
		}
		if err := s.storeRoomAhead(ctx, ledger.tx, write.artifactID, write.state, write.point, "an ask that its document already shows"); err != nil {
			return AskBlockText{}, err
		}
	}
	return *stored, nil
}

func askBlockBodyChanges(current askBlock, edit AskBlockEdit) bool {
	edit = withoutUnchanged(current, edit)
	return edit.Question != nil || edit.Options != nil
}

func withoutUnchanged(current askBlock, edit AskBlockEdit) AskBlockEdit {
	if edit.Question != nil && asksQuestion(current, edit) {
		edit.Question = nil
	}
	if edit.Options != nil && reflect.DeepEqual(normalizeAskOptions(*edit.Options), current.options) {
		edit.Options = nil
	}
	return edit
}

func asksQuestion(current askBlock, edit AskBlockEdit) bool {
	question := normalizeAskQuestion(*edit.Question)
	if !edit.QuestionMarkdown {
		return current.asksPlainQuestion(question, edit.lines())
	}
	markdown, err := questionMarkdownOf(current.node)
	return err == nil && question == markdown
}

func (block askBlock) asksPlainQuestion(question string, lines lineWriter) bool {
	if question == block.question {
		return true
	}
	content, _ := pmdoc.TypedContent(block.node)
	return slices.EqualFunc(questionParagraphs(question, lines), askBlockParagraphs(content), rendersTheSame)
}

func askBlockChildren(current askBlock, edit AskBlockEdit, budget *pmdoc.WriteBudget) ([]*pmdoc.Node, error) {
	content, readings := pmdoc.TypedContent(current.node)
	paragraphs := askBlockParagraphs(content)
	lists := askBlockLists(current.node)

	edit = withoutUnchanged(current, edit)

	if edit.Question != nil {
		build := func(question string, budget *pmdoc.WriteBudget) ([]*pmdoc.Node, error) {
			return questionBlocks(question, budget, edit.lines())
		}
		if edit.QuestionMarkdown {
			build = questionMarkdownBlocks
		}
		rebuilt, err := build(normalizeAskQuestion(*edit.Question), budget)
		if err != nil {
			return nil, err
		}
		paragraphs = rebuilt
	}

	if edit.Options != nil {
		if len(lists) > 1 {
			return nil, &ErrAskBlockUnrepresentable{Field: "options", Reason: "this decision holds more than one " +
				"bullet list, so an options edit cannot say which list an option is in; send the question alone, " +
				"and edit the options once the decision reads as one"}
		}
		rebuilt, err := editedOptionList(optionListOf(lists), normalizeAskOptions(*edit.Options), budget, edit.lines())
		if err != nil {
			return nil, err
		}
		lists = nil
		if rebuilt != nil {
			lists = []*pmdoc.Node{rebuilt}
		}
	}

	children := append([]*pmdoc.Node{}, paragraphs...)
	children = append(children, lists...)
	return append(children, readings...), nil
}

func askBlockParagraphs(content []*pmdoc.Node) []*pmdoc.Node {
	paragraphs := []*pmdoc.Node{}
	for _, child := range content {
		if child.Type != "bullet_list" {
			paragraphs = append(paragraphs, child)
		}
	}
	return paragraphs
}

func askBlockLists(block *pmdoc.Node) []*pmdoc.Node {
	lists := []*pmdoc.Node{}
	for _, child := range block.Children {
		if child.Type == "bullet_list" {
			lists = append(lists, child)
		}
	}
	return lists
}

func optionListOf(lists []*pmdoc.Node) *pmdoc.Node {
	if len(lists) != 1 {
		return nil
	}
	return lists[0]
}

func questionBlocks(question string, budget *pmdoc.WriteBudget, lines lineWriter) ([]*pmdoc.Node, error) {
	if err := budget.RefusePlainText(question); err != nil {
		return nil, err
	}
	rebuilt, refusal, err := parsedBlockBody(questionParagraphs(question, lines), budget)
	if err != nil {
		return nil, err
	}
	if refusal != "" {
		return nil, &ErrAskBlockUnrepresentable{Field: "question", Reason: refusal}
	}
	return rebuilt, refuseNonParagraphs(rebuilt)
}

func refuseNonParagraphs(rebuilt []*pmdoc.Node) error {
	for _, node := range rebuilt {
		if node.Type != "paragraph" {
			return &ErrAskBlockUnrepresentable{
				Field:  "question",
				Reason: "the text reads as a " + node.Type + " rather than a question paragraph",
			}
		}
	}
	if len(rebuilt) == 0 {
		return &ErrAskBlockUnrepresentable{Field: "question", Reason: "the question is empty"}
	}
	return nil
}

func questionMarkdownBlocks(question string, budget *pmdoc.WriteBudget) ([]*pmdoc.Node, error) {
	doc, err := pmdoc.ParseFragmentHolding(question, false, budget, nil)
	if err != nil && !errors.Is(err, pmdoc.ErrSchema) {
		return nil, err
	}
	if err != nil {
		return nil, &ErrAskBlockUnrepresentable{Field: "question", Reason: "the text would leave the document's markdown unreadable"}
	}
	return doc.Children, refuseNonParagraphs(doc.Children)
}

// AskBlockWords is what a question's block asks. Question is the text as the asks row holds it, and
// Markdown is the same text with its links and marks.
type AskBlockWords struct {
	Question, Markdown string
	Options            []model.AskOption
	Multiple           bool
}

func (words AskBlockWords) asks(read AskBlockWords) bool {
	return words.Markdown == read.Markdown && words.Multiple == read.Multiple &&
		slices.EqualFunc(words.Options, read.Options, func(option, other model.AskOption) bool {
			return option.Label == other.Label && option.Description == other.Description
		})
}

func askBlockWords(block askBlock, render func() (string, error)) (AskBlockWords, error) {
	markdown, err := render()
	if err != nil && !errors.Is(err, ErrDocSchema) {
		return AskBlockWords{}, err
	}
	if err == nil {
		if words, err := AskBlockWording(markdown, block.id); err == nil {
			return words, nil
		}
	}
	return AskBlockWords{Question: block.question, Markdown: block.question, Options: block.options, Multiple: block.multiple}, nil
}

func AskBlockQuestionMarkdown(markdown, blockID string) (string, error) {
	words, err := AskBlockWording(markdown, blockID)
	return words.Markdown, err
}

func AskBlockWording(markdown, blockID string) (AskBlockWords, error) {
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return AskBlockWords{}, fmt.Errorf("parse the document: %w", err)
	}
	block, _, err := askBlockToEdit(tree, blockID)
	if err != nil {
		return AskBlockWords{}, err
	}
	question, err := questionMarkdownOf(block.node)
	if err != nil {
		return AskBlockWords{}, err
	}
	return AskBlockWords{Question: block.question, Markdown: question, Options: block.options, Multiple: block.multiple}, nil
}

func questionMarkdownOf(block *pmdoc.Node) (string, error) {
	content, _ := pmdoc.TypedContent(block)
	markdown, err := renderTree(&pmdoc.Node{Type: "doc", Children: askBlockParagraphs(content)})
	if err != nil {
		return "", err
	}
	return normalizeAskQuestion(markdown), nil
}

func refuseDroppedInlines(before, after *pmdoc.Node) error {
	pictures, linked, links := inlineTargets(before)
	keptPictures, keptLinked, keptLinks := inlineTargets(after)
	for _, picture := range pictures {
		if !slices.Contains(keptPictures, picture) {
			return &ErrAskBlockUnrepresentable{Field: "question", Reason: fmt.Sprintf("it drops the picture %q", picture)}
		}
	}
	for _, held := range linked {
		if !slices.Contains(keptLinked, held) {
			return &ErrAskBlockUnrepresentable{Field: "question", Reason: fmt.Sprintf("it drops or changes the link %q or its title on the picture %q", held.link, held.picture)}
		}
	}
	for _, link := range links {
		if !slices.Contains(keptLinks, link) {
			return &ErrAskBlockUnrepresentable{Field: "question", Reason: fmt.Sprintf("it drops the link %q", link)}
		}
	}
	return nil
}

type linkedPicture struct{ picture, link, title string }

func inlineTargets(block *pmdoc.Node) (pictures []string, linked []linkedPicture, links []string) {
	var walk func(node *pmdoc.Node)
	walk = func(node *pmdoc.Node) {
		if node.Type == "image" {
			attrs, _ := node.Attrs.Core.(pmdoc.ImageAttrs)
			pictures = append(pictures, attrs.Src.Value())
			if link := attrs.Link.Or(""); link != "" {
				linked = append(linked, linkedPicture{picture: attrs.Src.Value(), link: link, title: attrs.LinkTitle.Or("")})
			}
		}
		for _, mark := range node.Marks {
			if mark.Type == "link" {
				attrs, _ := mark.Attrs.Core.(pmdoc.LinkAttrs)
				links = append(links, attrs.Href.Value())
			}
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	content, _ := pmdoc.TypedContent(block)
	for _, child := range content {
		if child.Type != "bullet_list" {
			walk(child)
		}
	}
	return pictures, linked, links
}

func parsedBlockBody(nodes []*pmdoc.Node, budget *pmdoc.WriteBudget) (parsed []*pmdoc.Node, refusal string, err error) {
	body := &pmdoc.Node{Type: "doc", Children: nodes}
	markdown, err := renderTree(body)
	if err != nil && !errors.Is(err, ErrDocSchema) {
		return nil, "", err
	}
	if err != nil {
		return nil, "the text cannot be written as document markdown: " + err.Error(), nil
	}
	doc, err := pmdoc.ParseFragmentHolding(markdown, false, budget, body)
	if err != nil && !errors.Is(err, pmdoc.ErrSchema) {
		return nil, "", err
	}
	if err != nil {
		return nil, "the text would leave the document's markdown unreadable", nil
	}
	return doc.Children, "", nil
}

func verifyAskBlockRoundTrip(next *pmdoc.Node, blockID string, want AskBlockText, wroteBody bool) error {
	block, err := askBlockOf(next, blockID)
	if err != nil {
		return err
	}
	if err := compareAskBlockText(block, want); err != nil {
		return err
	}
	if !wroteBody {
		return nil
	}
	markdown, err := renderTree(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{block.node}})
	if err != nil && !errors.Is(err, ErrDocSchema) {
		return err
	}
	if err != nil {
		return &ErrAskBlockUnrepresentable{Field: "block", Reason: "the text cannot be written as document markdown"}
	}
	rendered, err := pmdoc.ParseRendering(markdown)
	if err != nil && !errors.Is(err, pmdoc.ErrSchema) {
		return err
	}
	if err != nil {
		return &ErrAskBlockUnrepresentable{
			Field:  "block",
			Reason: "the text would leave the document's markdown unreadable",
		}
	}
	reparsed, err := askBlockOf(rendered, blockID)
	if err != nil {
		return &ErrAskBlockUnrepresentable{Field: "block", Reason: "the text does not survive the document's markdown"}
	}
	return compareAskBlockText(reparsed, want)
}

func writeDecidedWording(node *pmdoc.Node, ask asks.Ask) (bool, error) {
	current, err := parseAskBlock(node)
	if err != nil {
		return false, err
	}
	decided := ask.Previous()
	if current.asks(decided) {
		return false, nil
	}
	children, err := askBlockChildren(current, AskBlockEdit{Question: &decided.Question, Options: &decided.Options, rowText: true}, pmdoc.NewWriteBudget())
	if err != nil {
		return false, err
	}
	return writeDecidedChildren(node, children, decided)
}

func writeDecidedChildren(node *pmdoc.Node, children []*pmdoc.Node, decided model.AskEditPrevious) (bool, error) {
	written := attributesOf(node)
	written.Children = children
	view := pmdoc.AskOf(written)
	view.SetMultiple(decided.Multiple)
	view.SetUrgency(pmdoc.AskUrgency(decided.Urgency))
	reads, err := parseAskBlock(written)
	if err != nil {
		return false, err
	}
	if !reads.asks(decided) {
		return false, errors.New("the block does not read back as the wording its ask was decided on")
	}
	node.Attrs, node.Children = written.Attrs, written.Children
	return true, nil
}

func askBlockOf(tree *pmdoc.Node, blockID string) (askBlock, error) {
	block, unreadable, err := collectedAskBlock(tree, blockID)
	switch {
	case err != nil:
		return askBlock{}, err
	case unreadable != nil:
		return askBlock{}, &ErrAskBlockUnrepresentable{Field: "block", Reason: unreadable.reason.Error()}
	}
	return block, nil
}

func askBlockToEdit(tree *pmdoc.Node, blockID string) (block askBlock, emptyQuestion bool, err error) {
	block, unreadable, err := collectedAskBlock(tree, blockID)
	if err != nil || unreadable == nil {
		return block, false, err
	}
	lenient, lenientErr := parseAskBlockLeniently(unreadable.node)
	if lenientErr != nil || lenient.question != "" {
		return askBlock{}, false, &ErrAskBlockUnrepresentable{Field: "block", Reason: unreadable.reason.Error()}
	}
	return lenient, true, nil
}

func collectedAskBlock(tree *pmdoc.Node, blockID string) (askBlock, *invalidAskBlock, error) {
	blocks, invalid, err := collectAskBlocksForSettlement(tree)
	if err != nil {
		return askBlock{}, nil, err
	}
	for index, candidate := range invalid {
		if candidate.id == blockID {
			return askBlock{}, &invalid[index], nil
		}
	}
	for _, candidate := range blocks {
		if candidate.id == blockID {
			return candidate, nil, nil
		}
	}
	return askBlock{}, nil, fmt.Errorf("%w: ask block %q", pmdoc.ErrTargetNotFound, blockID)
}

func compareAskBlockText(block askBlock, want AskBlockText) error {
	if block.question != want.Question {
		return &ErrAskBlockUnrepresentable{
			Field:  "question",
			Reason: fmt.Sprintf("the block carries it as %q", block.question),
		}
	}
	if !reflect.DeepEqual(block.options, want.Options) {
		return &ErrAskBlockUnrepresentable{Field: "options", Reason: askOptionsDifference(block.options, want.Options)}
	}
	if block.multiple != want.Multiple {
		return &ErrAskBlockUnrepresentable{Field: "multiple", Reason: "the block carries a different value"}
	}
	if block.urgency != want.Urgency {
		return &ErrAskBlockUnrepresentable{Field: "urgency", Reason: "the block carries a different value"}
	}
	return nil
}

func askOptionsDifference(got, want []model.AskOption) string {
	if len(got) != len(want) {
		return fmt.Sprintf("the block carries %d options, not %d", len(got), len(want))
	}
	for index := range want {
		if got[index] == want[index] {
			continue
		}
		if got[index].Label != want[index].Label && strings.Contains(want[index].Label, ": ") {
			return fmt.Sprintf("option %d's label may not contain %q, which separates a label from its description; "+
				"the block reads it as %q", index+1, ": ", got[index].Label)
		}
		return fmt.Sprintf("the block carries option %d as %q/%q, not %q/%q", index+1,
			got[index].Label, got[index].Description, want[index].Label, want[index].Description)
	}
	return "the block carries different options"
}

func questionParagraphs(question string, lines lineWriter) []*pmdoc.Node {
	parts := strings.Split(question, "\n\n")
	paragraphs := make([]*pmdoc.Node, 0, len(parts))
	for _, part := range parts {
		paragraphs = append(paragraphs, &pmdoc.Node{Type: "paragraph", Children: lines(part)})
	}
	return paragraphs
}

func writesNothingButItsText(node *pmdoc.Node) bool {
	return rendersTheSame(node, &pmdoc.Node{Type: "paragraph", Children: textAndBreaksOf(node)})
}

func textAndBreaksOf(node *pmdoc.Node) []*pmdoc.Node {
	inline := make([]*pmdoc.Node, 0, len(node.Children))
	for _, child := range node.Children {
		if child.Type != "text" && child.Type != "hardbreak" {
			continue
		}
		unmarked := *child
		unmarked.Marks = nil
		inline = append(inline, &unmarked)
	}
	return inline
}

func inlineWithHardBreaks(text string) []*pmdoc.Node {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	inline := make([]*pmdoc.Node, 0, len(lines)*2-1)
	for index, line := range lines {
		if index > 0 {
			inline = append(inline, &pmdoc.Node{Type: "hardbreak"})
		}
		if line != "" {
			inline = append(inline, &pmdoc.Node{Type: "text", Text: line})
		}
	}
	return inline
}

func normalizeAskQuestion(question string) string {
	parts := strings.Split(question, "\n\n")
	for index := range parts {
		parts[index] = strings.TrimSpace(parts[index])
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func normalizeAskOptions(options []model.AskOption) []model.AskOption {
	normalized := make([]model.AskOption, 0, len(options))
	for _, option := range options {
		normalized = append(normalized, model.AskOption{
			Label:       strings.TrimSpace(option.Label),
			Description: strings.TrimSpace(option.Description),
		})
	}
	return normalized
}

func refuseEmptyQuestionEdit(block askBlock, edit AskBlockEdit) error {
	content, _ := pmdoc.TypedContent(block.node)
	for _, child := range content {
		if child.Type == "bullet_list" || writesNothingButItsText(child) {
			continue
		}
		quoted, err := quotedAskChild(child)
		if err != nil {
			return err
		}
		loses := fmt.Sprintf("ask block %q has an empty question, and writing a question into it would delete what one of its "+
			"paragraphs holds, which is no text: %s; ", block.id, quoted)
		if broken := pmdoc.AskContentError(block.node); broken != nil {
			return &ErrAskBlockUnrepresentable{Field: "block", Reason: loses + broken.Error() +
				", and a document edit that leaves it so is refused, so no insert of the question applies - " +
				"write the question in the document editor, which keeps what the paragraph holds"}
		}
		insert := "after that paragraph's block once the document has settled its block ids (a few seconds)"
		if id := child.ID(); id != "" {
			insert = fmt.Sprintf("after %q", "block:"+id)
		}
		return &ErrAskBlockUnrepresentable{Field: "block", Reason: loses + fmt.Sprintf(
			"write the question beside that paragraph instead - a document edit inserting it %s (dispatch doc-edit) "+
				"writes it into the decision, and so does the document editor; either keeps what the paragraph holds",
			insert)}
	}
	if edit.Question != nil && normalizeAskQuestion(*edit.Question) != "" {
		return nil
	}
	return &ErrAskBlockUnrepresentable{Field: "block", Reason: fmt.Sprintf(
		"ask block %q has an empty question; send this ask edit again with a question, which writes it into "+
			"the block", block.id)}
}

func quotedAskChild(child *pmdoc.Node) (string, error) {
	markdown, err := renderBlock(child)
	if err != nil {
		return "", fmt.Errorf("render a block of a broken ask: %w", err)
	}
	name := "a block with no id"
	if id := child.ID(); id != "" {
		name = fmt.Sprintf("block %q", id)
	}
	return fmt.Sprintf("%s (%s) reads %q", name, child.Type, strings.TrimSpace(markdown)), nil
}

func renderBlock(block *pmdoc.Node) (string, error) {
	return pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{block}})
}

func refuseAskContentEdit(tree *pmdoc.Node, block askBlock) error {
	broken := pmdoc.AskContentError(block.node)
	if broken == nil {
		return nil
	}
	children := block.node.Children
	parts := make([]string, 0, len(children))
	settled := pmdoc.BlockIDRepairCount(tree) == 0
	for _, child := range children {
		quoted, err := quotedAskChild(child)
		if err != nil {
			return err
		}
		if child.ID() == "" {
			settled = false
		}
		parts = append(parts, quoted)
	}
	reason := broken.Error() + "; the ask-edit route does not rebuild a decision that breaks its content rule"
	quoted := "; its blocks are: " + strings.Join(parts, "; ")
	var plan askRepairPlan
	if settled {
		plan = planAskRepair(tree, block.node)
	}
	switch {
	case !settled:
		reason += ", and the document has not settled its block ids yet (a block has no id, or an id repeats), " +
			"so a document edit (dispatch doc-edit, deleting a block by its id) cannot name its blocks now; " +
			"retry the edit once the document settles (a few seconds)"
	case len(plan.drop) > 0:
		reason += askRepairStep(plan)
	case plan.holder:
		reason += ", and no document edit deleting blocks of this decision leaves every decision it changes " +
			"readable: a delete inside this one changes the decision holding it, which such an edit may not " +
			"leave unreadable, and these deletes would; this decision is repaired in the document editor"
	case plan.blocked != nil:
		reason += ", and no document edit deleting this decision's blocks, or those of a decision nested in it, " +
			"leaves it valid, since with them deleted " + plan.blocked.Error() + ", which needs words written, " +
			"not blocks deleted; this decision is repaired in the document editor"
	default:
		reason += ", and no document edit deleting this decision's blocks, or those of a decision nested in it, " +
			"leaves it valid; this decision is repaired in the document editor"
	}
	return &ErrAskBlockUnrepresentable{Field: "block", Reason: reason + quoted}
}
