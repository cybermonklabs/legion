package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	onePlaceText             = "Intro.\n\nA blue sky.\n\nOther.\n\nTail.\n"
	onePlaceWithoutSuggested = "Intro.Tail."
)

type onePlaceKind struct {
	name, table string
	mark        MarkKind
	suggests    string
	with        string
	closed      bool
}

var (
	onePlaceOpenComment     = onePlaceKind{name: "the open comment", table: "comments", mark: MarkComment}
	onePlaceResolvedComment = onePlaceKind{name: "the resolved comment", table: "comments", mark: MarkComment, closed: true}
	onePlaceOpenAsk         = onePlaceKind{name: "the open ask", table: "asks", mark: MarkAsk}
	onePlaceAnsweredAsk     = onePlaceKind{name: "the answered ask", table: "asks", mark: MarkAsk, closed: true}
	onePlaceReplace         = onePlaceKind{name: "the replace suggestion", table: "comments", mark: MarkSuggestion, suggests: "replace", with: "green"}
	onePlaceDelete          = onePlaceKind{name: "the delete suggestion", table: "comments", mark: MarkSuggestion, suggests: "delete"}
	onePlaceInsert          = onePlaceKind{name: "the insert suggestion", table: "comments", mark: MarkSuggestion, suggests: "insert"}

	onePlaceComments = []onePlaceKind{onePlaceOpenComment, onePlaceResolvedComment}
	onePlaceEveryRow = []onePlaceKind{onePlaceOpenComment, onePlaceResolvedComment, onePlaceOpenAsk, onePlaceAnsweredAsk, onePlaceReplace}
)

type onePlaceAnchor struct {
	onePlaceKind
	id, quote, block string
}

type onePlaceDocument struct {
	service    *Service
	artifactID string
	anchors    []onePlaceAnchor
}

type onePlaceWant struct {
	drawn, quote string
	keeps        string
	names        string
	cleared      bool
}

type onePlaceStep struct {
	edits []onePlaceEdit
	want  onePlaceWant
}

type onePlaceRow struct {
	name            string
	markdown, quote string
	steps           []onePlaceStep
}

func newOnePlaceService(t *testing.T) *Service {
	t.Helper()
	service := newTestServiceOn(t, storetest.Open(t))
	service.settle = time.Hour
	service.editNoticeQuiet = 30 * time.Second
	holdRoomsResident(t, service)
	return service
}

func newOnePlaceText(t *testing.T, service *Service, markdown string) *onePlaceDocument {
	t.Helper()
	d := &onePlaceDocument{service: service, artifactID: createDocument(t, service.store, "# First")}
	seedServiceText(t, service, d.artifactID, markdown)
	return d
}

func newOnePlaceDocument(t *testing.T, service *Service, markdown, quote string, kinds ...onePlaceKind) *onePlaceDocument {
	t.Helper()
	d := newOnePlaceText(t, service, markdown)
	for _, kind := range kinds {
		d.anchorOn(t, quote, kind)
	}
	settleCurrentGeneration(t, service, d.artifactID)
	return d
}

func (d *onePlaceDocument) anchorOn(t *testing.T, quote string, kind onePlaceKind) {
	t.Helper()
	d.anchorOnOccurrence(t, quote, nil, kind)
}

func newOnePlaceDocumentOnOccurrence(t *testing.T, service *Service, markdown, quote string, occurrence int, kinds ...onePlaceKind) *onePlaceDocument {
	t.Helper()
	d := newOnePlaceText(t, service, markdown)
	for _, kind := range kinds {
		d.anchorOnOccurrence(t, quote, &occurrence, kind)
	}
	settleCurrentGeneration(t, service, d.artifactID)
	return d
}

func (d *onePlaceDocument) anchorOnOccurrence(t *testing.T, quote string, occurrence *int, kind onePlaceKind) {
	t.Helper()
	mark := MarkSpec{Kind: kind.mark, ID: uuid.NewString(), By: model.Actor{Kind: "user", ID: "alice"}}
	var (
		anchored Anchored
		err      error
	)
	if kind.suggests == "" {
		anchored, err = joinedMarkQuote(d.service, d.artifactID, mark, quote, occurrence)
	} else {
		browserMarkOnOccurrence(t, d.service, d.artifactID, string(kind.mark), quote, occurrence, pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{
			ID: pmdoc.Some(mark.ID), By: pmdoc.Some("user:alice"), Kind: pmdoc.Some(kind.suggests),
		}})
		anchored, err = d.service.VerifyMark(context.Background(), d.artifactID, kind.mark, mark.ID)
	}
	if err != nil {
		t.Fatalf("mark %q for %s: %v", quote, kind.name, err)
	}
	if anchored.Quote != quote || anchored.BlockID == "" {
		t.Fatalf("%s was created on %q in the block %q, want %q in a block", kind.name, anchored.Quote, anchored.BlockID, quote)
	}
	d.record(t, kind, mark.ID, anchored)
}

func newOnePlaceOverTwoParagraphs(t *testing.T, service *Service, markdown string, first int, kinds ...onePlaceKind) *onePlaceDocument {
	t.Helper()
	d := newOnePlaceText(t, service, markdown)
	for _, kind := range kinds {
		id := uuid.NewString()
		d.peerEdits(t, func(_ *testing.T, tree *pmdoc.Node) {
			for _, block := range tree.Children[first : first+2] {
				for _, run := range block.Children {
					run.Marks = append(run.Marks, pmdoc.Mark{Type: string(kind.mark), Attrs: testRecordMarkAttrs(id, "user:alice")})
				}
			}
		})
		anchored, err := service.VerifyMark(context.Background(), d.artifactID, kind.mark, id)
		if err != nil {
			t.Fatalf("read the mark the browser made for %s: %v", kind.name, err)
		}
		if anchored.BlockID != "" {
			t.Fatalf("%s over two paragraphs was created in the block %q, want no block", kind.name, anchored.BlockID)
		}
		d.record(t, kind, id, anchored)
	}
	settleCurrentGeneration(t, service, d.artifactID)
	return d
}

func (d *onePlaceDocument) anchorOnBlocks(t *testing.T, kind onePlaceKind, blocks ...int) Anchored {
	t.Helper()
	id := uuid.NewString()
	attrs := testRecordMarkAttrs(id, "user:alice")
	if kind.suggests != "" {
		attrs = pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{ID: pmdoc.Some(id), By: pmdoc.Some("user:alice"), Kind: pmdoc.Some(kind.suggests)}}
	}
	d.peerEdits(t, func(_ *testing.T, tree *pmdoc.Node) {
		for _, block := range blocks {
			for _, run := range onePlaceTextblocks(tree)[block].Children {
				run.Marks = append(run.Marks, pmdoc.Mark{Type: string(kind.mark), Attrs: attrs})
			}
		}
	})
	anchored, err := d.service.VerifyMark(context.Background(), d.artifactID, kind.mark, id)
	if err != nil {
		t.Fatalf("read the mark the browser made for %s: %v", kind.name, err)
	}
	d.record(t, kind, id, anchored)
	return anchored
}

func (d *onePlaceDocument) record(t *testing.T, kind onePlaceKind, id string, anchored Anchored) {
	t.Helper()
	ctx := context.Background()
	anchor := map[string]any{"artifact_id": d.artifactID, "mark_id": id, "version": 1, "quote": anchored.Quote, "orphaned": false}
	if anchored.BlockID != "" {
		anchor["block_id"] = anchored.BlockID
	}
	encoded, err := json.Marshal(anchor)
	if err != nil {
		t.Fatalf("encode the anchor of %s: %v", kind.name, err)
	}
	insert := `insert into comments (id, issue_key, artifact_id, author, body, anchor)
		values ($1, $3, $4, '{"kind":"user","id":"alice"}', 'About this.', $2)`
	closing := `update comments set resolved = true, resolved_by = '{"kind":"user","id":"alice"}', resolved_at = now() where id = $1`
	if kind.table == "asks" {
		insert = `insert into asks (id, issue_key, artifact_id, author, question, anchor)
			values ($1, $3, $4, '{"kind":"user","id":"alice"}', 'Anchored ask', $2)`
		closing = `update asks set state = 'answered',
			answer = '{"selected":[],"text":"Yes.","user":"alice","at":"2026-01-01T00:00:00Z"}' where id = $1`
	}
	issueKey, owningDocument := ownerOfDocument(t, d.service, d.artifactID)
	tx, err := d.service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the insert of %s: %v", kind.name, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, insert, id, encoded, issueKey, owningDocument); err != nil {
		t.Fatalf("insert %s: %v", kind.name, err)
	}
	if kind.table == "asks" {
		if _, err := d.service.events.Append(ctx, tx, model.Event{
			IssueKey: issueKey, ArtifactID: owningDocument, Type: "ask.opened", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.NewAskEventPayload(model.Ask{ID: id}, model.ReferenceChanges{}, ""),
		}); err != nil {
			t.Fatalf("append the opening of %s: %v", kind.name, err)
		}
	}
	if kind.suggests != "" {
		if _, err := tx.Exec(ctx, `update comments set suggestion = jsonb_build_object('replace_with', $2::text, 'accepted', null) where id = $1`, id, kind.with); err != nil {
			t.Fatalf("make %s a suggestion: %v", kind.name, err)
		}
	}
	if kind.closed {
		facts.ExecItems(t, tx, closing, id)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the insert of %s: %v", kind.name, err)
	}
	d.anchors = append(d.anchors, onePlaceAnchor{onePlaceKind: kind, id: id, quote: anchored.Quote, block: anchored.BlockID})
}

func (d *onePlaceDocument) peerEdits(t *testing.T, edits ...onePlaceEdit) {
	t.Helper()
	for _, edit := range edits {
		if err := d.service.warmLiveDocument(context.Background(), d.artifactID); err != nil {
			t.Fatalf("load the room for the peer's edit: %v", err)
		}
		editAsPeer(t, d.service, d.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			edit(t, tree)
			return tree
		})
	}
}

func (d *onePlaceDocument) settle(t *testing.T) {
	t.Helper()
	settleCurrentGeneration(t, d.service, d.artifactID)
	settled := d.state(t)
	settleCurrentGeneration(t, d.service, d.artifactID)
	if again := d.state(t); again != settled {
		t.Errorf("a second settlement with no edit before it changed the document or a row:\n%s\nwas\n%s", again, settled)
	}
}

func (d *onePlaceDocument) state(t *testing.T) string {
	t.Helper()
	tree, err := wholeTree(persistedProofTree(t, d.service.store, d.artifactID))
	if err != nil {
		t.Fatalf("encode the stored document: %v", err)
	}
	state := []string{string(tree), fmt.Sprintf("version %d", latestVersionNumber(t, d.service, d.artifactID))}
	for _, anchor := range d.anchors {
		state = append(state, anchor.name+" "+d.row(t, anchor).raw)
	}
	return strings.Join(state, "\n")
}

func (d *onePlaceDocument) accepted(actor model.Actor) (AcceptedSuggestion, error) {
	suggestion := d.anchors[0]
	var accepted AcceptedSuggestion
	err := joinedWrite(d.service, func(ctx context.Context) (err error) {
		accepted, err = d.service.AcceptSuggestion(ctx, d.artifactID, suggestion.id, suggestion.id, suggestion.with, actor)
		return err
	})
	return accepted, err
}

func (d *onePlaceDocument) accept(actor model.Actor) error {
	accepted, err := d.accepted(actor)
	if err != nil {
		return err
	}
	tree, err := d.service.docTree(context.Background(), d.artifactID)
	if err != nil {
		return err
	}
	text := pmdoc.TextContent(tree)
	for line := range strings.Lines(accepted.Sentence) {
		if !strings.Contains(text, strings.TrimSpace(line)) {
			return fmt.Errorf("the accept answered the sentence %q, and the document holds no %q:\n%s", accepted.Sentence, line, text)
		}
	}
	if with := d.anchors[0].with; !strings.Contains(accepted.Sentence, with) {
		return fmt.Errorf("the accept of %q answered the sentence %q", with, accepted.Sentence)
	}
	if accepted.Sentence == "" && text != onePlaceWithoutSuggested {
		return fmt.Errorf("the accept of %s answered no sentence:\n%s", d.anchors[0].name, text)
	}
	return nil
}

func (d *onePlaceDocument) reject(actor model.Actor) error {
	suggestion := d.anchors[0].id
	return joinedWrite(d.service, func(ctx context.Context) error {
		return d.service.RejectSuggestion(ctx, d.artifactID, suggestion, suggestion, actor)
	})
}

func (d *onePlaceDocument) upload(t *testing.T, find, with string) {
	t.Helper()
	markdown, err := d.service.Text(context.Background(), d.artifactID)
	if err != nil {
		t.Fatalf("read the text to upload: %v", err)
	}
	if strings.Count(markdown, find) != 1 {
		t.Fatalf("the text to upload holds %q %d times, want once:\n%s", find, strings.Count(markdown, find), markdown)
	}
	if _, err := joinedReplaceText(d.service, d.artifactID, strings.Replace(markdown, find, with, 1), model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("upload the text: %v", err)
	}
}

func (d *onePlaceDocument) requireDrawn(t *testing.T, when, want string) {
	t.Helper()
	tree := liveTree(t, d.service, d.artifactID)
	for _, anchor := range d.anchors {
		if drawn := drawPlaces(tree, anchor.mark, anchor.id); drawn != want {
			t.Fatalf("%s the marks of %s stand on\n\t%s\nwant\n\t%s", when, anchor.name, drawn, want)
		}
	}
}

func (d *onePlaceDocument) requireStanding(t *testing.T, when, want string) {
	t.Helper()
	d.requireDrawn(t, when, want)
	for _, anchor := range d.anchors {
		if d.row(t, anchor).orphaned {
			t.Errorf("%s %s is an orphan, though its marks stand on\n\t%s", when, anchor.name, want)
		}
	}
}

func (d *onePlaceDocument) requireDrawnUntilSettled(t *testing.T, when, want string) {
	t.Helper()
	d.requireDrawn(t, when, want)
	d.settle(t)
	d.requireDrawn(t, when+" and two settlements", want)
}

func (d *onePlaceDocument) requireRefusedAccept(t *testing.T, actor model.Actor) {
	t.Helper()
	document := func() (tree *pmdoc.Node, encoded string) {
		tree = liveTree(t, d.service, d.artifactID)
		raw, err := pmdoctest.EncodeTokenJSON(tree)
		if err != nil {
			t.Fatalf("encode the document: %v", err)
		}
		return tree, string(raw)
	}
	suggestion := d.anchors[0]
	tree, before := document()
	marked := len(markedBlocks(drawPlaces(tree, suggestion.mark, suggestion.id))) > 0
	err := d.accept(actor)
	var refused *ErrInvalidOp
	if namesItsText := errors.As(err, &refused) && refused.Field == "anchor"; namesItsText != marked || (!marked && !errors.Is(err, ErrAnchorOrphaned)) {
		t.Errorf("the accept of %s, with its mark on text %t, answers %v, want a refusal that names its anchor, or %v without a mark", suggestion.name, marked, err, ErrAnchorOrphaned)
	}
	if _, after := document(); after != before {
		t.Errorf("the refused accept of %s left the document\n\t%s\nwant it unchanged\n\t%s", suggestion.name, after, before)
	}
	if t.Failed() {
		t.FailNow()
	}
}

type onePlaceStoredRow struct {
	raw, block, cleared, quote string
	orphaned                   bool
}

func (d *onePlaceDocument) row(t *testing.T, anchor onePlaceAnchor) onePlaceStoredRow {
	t.Helper()
	var row onePlaceStoredRow
	if err := d.service.store.Pool.QueryRow(context.Background(), `
		select anchor::text, coalesce(anchor->>'block_id', ''), coalesce(anchor->>'cleared_block_id', ''),
			coalesce(anchor->>'quote', ''), coalesce((anchor->>'orphaned')::boolean, false)
		from `+anchor.table+` where id = $1
	`, anchor.id).Scan(&row.raw, &row.block, &row.cleared, &row.quote, &row.orphaned); err != nil {
		t.Fatalf("read the row of %s: %v", anchor.name, err)
	}
	return row
}

func (d *onePlaceDocument) require(t *testing.T, want onePlaceWant) {
	t.Helper()
	tree := persistedProofTree(t, d.service.store, d.artifactID)
	wantMarked := markedBlocks(want.drawn)
	for _, anchor := range d.anchors {
		if drawn := drawPlaces(tree, anchor.mark, anchor.id); drawn != want.drawn {
			t.Errorf("the marks of %s stand on\n\t%s\nwant\n\t%s", anchor.name, drawn, want.drawn)
		}
		row := d.row(t, anchor)
		wantQuote := want.quote
		if anchor.closed {
			wantQuote = strings.TrimSpace(anchor.quote)
		}
		if strings.TrimSpace(row.quote) != wantQuote && (len(wantMarked) < 2 || withoutSpace(row.quote) != withoutSpace(wantQuote)) {
			t.Errorf("the quote of %s = %q, want %q", anchor.name, row.quote, wantQuote)
		}
		if wantOrphan := len(wantMarked) == 0; row.orphaned != wantOrphan {
			t.Errorf("%s is an orphan = %t, want %t", anchor.name, row.orphaned, wantOrphan)
		}
		wantBlock := "no block of the document"
		switch {
		case want.names != "":
			wantBlock = want.names
		case len(wantMarked) == 1:
			wantBlock = fmt.Sprintf("block %d", wantMarked[0])
		case len(wantMarked) == 0 && want.keeps != "":
			wantBlock = fmt.Sprintf("block %d", blockOfText(t, tree, want.keeps))
		}
		block := namedBlock(tree, row.block)
		if want.names != "" {
			block = namedNode(tree, row.block)
		}
		if block != wantBlock {
			t.Errorf("the row of %s names %s, want %s, in\n\t%s", anchor.name, block, wantBlock, want.drawn)
		}
		if want.cleared && (row.block != "" || row.cleared != anchor.block) {
			t.Errorf("the row of %s holds the block id %q and the record of the clear %q, want no block id and the record of %q",
				anchor.name, row.block, row.cleared, anchor.block)
		}
	}
}

func (d *onePlaceDocument) run(t *testing.T, steps []onePlaceStep) {
	t.Helper()
	for index, step := range steps {
		t.Logf("step %d of %d", index+1, len(steps))
		d.peerEdits(t, step.edits...)
		d.settle(t)
		d.require(t, step.want)
	}
}

func runOnePlaceRows(t *testing.T, kinds []onePlaceKind, rows []onePlaceRow) {
	t.Helper()
	service := newOnePlaceService(t)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			newOnePlaceDocument(t, service, row.markdown, row.quote, kinds...).run(t, row.steps)
		})
	}
}

func onePlaceTextblocks(tree *pmdoc.Node) []*pmdoc.Node {
	var blocks []*pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "paragraph" {
			blocks = append(blocks, node)
		}
		return true
	})
	return blocks
}

func carriesOnePlaceMark(run *pmdoc.Node, kind MarkKind, id string) bool {
	return slices.ContainsFunc(run.Marks, func(mark pmdoc.Mark) bool {
		held, ok := mark.Attrs.ID().Get()
		return mark.Type == string(kind) && ok && held == id
	})
}

func drawPlaces(tree *pmdoc.Node, kind MarkKind, id string) string {
	var blocks []string
	for _, block := range onePlaceTextblocks(tree) {
		var drawn strings.Builder
		inside := false
		for _, run := range block.Children {
			if marked := carriesOnePlaceMark(run, kind, id); marked != inside {
				drawn.WriteString(map[bool]string{true: "[", false: "]"}[marked])
				inside = marked
			}
			if run.Type == "hardbreak" {
				drawn.WriteString("⏎")
			}
			drawn.WriteString(run.Text)
		}
		if inside {
			drawn.WriteString("]")
		}
		blocks = append(blocks, drawn.String())
	}
	return strings.Join(blocks, " | ")
}

func withoutSpace(text string) string { return strings.Join(strings.Fields(text), "") }

func markedBlocks(drawn string) []int {
	var marked []int
	for index, block := range strings.Split(drawn, " | ") {
		if strings.Contains(block, "[") {
			marked = append(marked, index)
		}
	}
	return marked
}

func namedBlock(tree *pmdoc.Node, id string) string {
	for index, block := range onePlaceTextblocks(tree) {
		if id != "" && block.ID() == id {
			return fmt.Sprintf("block %d", index)
		}
	}
	return "no block of the document"
}

func namedNode(tree *pmdoc.Node, id string) string {
	named := namedBlock(tree, id)
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id != "" && node.ID() == id && node.Type != "paragraph" {
			named = node.Type
		}
		return true
	})
	return named
}

func blockOfText(t *testing.T, tree *pmdoc.Node, text string) int {
	t.Helper()
	index := slices.IndexFunc(onePlaceTextblocks(tree), func(block *pmdoc.Node) bool { return pmdoc.TextContent(block) == text })
	if index < 0 {
		t.Fatalf("no block of the document holds the text %q", text)
	}
	return index
}

type onePlaceEdit func(t *testing.T, tree *pmdoc.Node)

func freshBlockID(block *pmdoc.Node) { block.SetID(pmdoc.MintBlockID()) }
func sameBlockID(*pmdoc.Node)        {}
func noBlockID(block *pmdoc.Node)    { block.Attrs.BlockID = pmdoc.Attr[string]{} }

func copyOfNode(node *pmdoc.Node) *pmdoc.Node {
	copied := *node
	copied.Marks = slices.Clone(node.Marks)
	copied.Children = nil
	for _, child := range node.Children {
		copied.Children = append(copied.Children, copyOfNode(child))
	}
	return &copied
}

func splitRuns(runs []*pmdoc.Node, at int) (before, after []*pmdoc.Node) {
	for _, run := range runs {
		length := len(pmdoc.TextContent(run))
		switch {
		case at >= length:
			before = append(before, run)
		case at <= 0:
			after = append(after, run)
		default:
			left, right := copyOfNode(run), copyOfNode(run)
			left.Text, right.Text = run.Text[:at], run.Text[at:]
			before, after = append(before, left), append(after, right)
		}
		at -= length
	}
	return before, after
}

func offsetIn(t *testing.T, block *pmdoc.Node, words string) int {
	t.Helper()
	text := pmdoc.TextContent(block)
	at := strings.Index(text, words)
	if at < 0 {
		t.Fatalf("the block %q does not hold %q", text, words)
	}
	return at
}

func takeRuns(t *testing.T, block *pmdoc.Node, words string) []*pmdoc.Node {
	t.Helper()
	at := offsetIn(t, block, words)
	before, rest := splitRuns(block.Children, at)
	taken, after := splitRuns(rest, len(words))
	block.Children = slices.Concat(before, taken, after)
	return taken
}

func putRuns(t *testing.T, block *pmdoc.Node, after string, runs []*pmdoc.Node) {
	t.Helper()
	at := 0
	if after != "" {
		at = offsetIn(t, block, after) + len(after)
	}
	left, right := splitRuns(block.Children, at)
	block.Children = slices.Concat(left, runs, right)
}

func copyBlock(from, to int, id func(*pmdoc.Node)) onePlaceEdit {
	return func(_ *testing.T, tree *pmdoc.Node) {
		copied := copyOfNode(tree.Children[from])
		id(copied)
		tree.Children = slices.Insert(tree.Children, to, copied)
	}
}

func cutBlock(at int, held **pmdoc.Node) onePlaceEdit {
	return func(_ *testing.T, tree *pmdoc.Node) {
		*held = copyOfNode(tree.Children[at])
		tree.Children = slices.Delete(tree.Children, at, at+1)
	}
}

func putBlock(at int, held **pmdoc.Node) onePlaceEdit {
	return func(_ *testing.T, tree *pmdoc.Node) {
		tree.Children = slices.Insert(tree.Children, at, copyOfNode(*held))
	}
}

func moveBlock(from, to int) onePlaceEdit {
	return func(_ *testing.T, tree *pmdoc.Node) {
		moved := tree.Children[from]
		tree.Children = slices.Insert(slices.Delete(tree.Children, from, from+1), to, moved)
	}
}

func cutOutBlock(at int) onePlaceEdit {
	return func(_ *testing.T, tree *pmdoc.Node) { tree.Children = slices.Delete(tree.Children, at, at+1) }
}

func writeParagraph(at int, text string) onePlaceEdit {
	return func(_ *testing.T, tree *pmdoc.Node) {
		added := &pmdoc.Node{Type: "paragraph"}
		if text != "" {
			added.Children = []*pmdoc.Node{{Type: "text", Text: text}}
		}
		added.SetID(pmdoc.MintBlockID())
		tree.Children = slices.Insert(tree.Children, at, added)
	}
}

func writeBehind(at int, text string) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		before := onePlaceTextblocks(tree)[at]
		written := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			for index, child := range node.Children {
				if child.Type == "list_item" && child.Children[0] == before {
					written = &pmdoc.Node{Type: "list_item", Attrs: child.Attrs, Children: []*pmdoc.Node{written}}
					noBlockID(written)
				} else if child != before {
					continue
				}
				node.Children = slices.Insert(slices.Clone(node.Children), index+1, written)
				return false
			}
			return true
		})
	}
}

func splitBlock(at int, before string) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		block := tree.Children[at]
		first, later := splitRuns(block.Children, offsetIn(t, block, before))
		added := &pmdoc.Node{Type: block.Type, Attrs: block.Attrs, Children: later}
		added.SetID(pmdoc.MintBlockID())
		block.Children = first
		tree.Children = slices.Insert(tree.Children, at+1, added)
	}
}

func copyWords(from int, words string, to int, after string) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		blocks := onePlaceTextblocks(tree)
		var copied []*pmdoc.Node
		for _, run := range takeRuns(t, blocks[from], words) {
			copied = append(copied, copyOfNode(run))
		}
		putRuns(t, blocks[to], after, copied)
	}
}

func moveWords(from int, words string, to int, after string) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		blocks := onePlaceTextblocks(tree)
		moved := takeRuns(t, blocks[from], words)
		blocks[from].Children = slices.DeleteFunc(blocks[from].Children, func(run *pmdoc.Node) bool { return slices.Contains(moved, run) })
		putRuns(t, blocks[to], after, moved)
	}
}

func deleteWords(at int, words string) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		block := onePlaceTextblocks(tree)[at]
		gone := takeRuns(t, block, words)
		block.Children = slices.DeleteFunc(block.Children, func(run *pmdoc.Node) bool { return slices.Contains(gone, run) })
	}
}

func pasteUnmarked(at int, after, words string) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		putRuns(t, onePlaceTextblocks(tree)[at], after, []*pmdoc.Node{{Type: "text", Text: words}})
	}
}

func unmarkWords(at int, words string) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		for _, run := range takeRuns(t, onePlaceTextblocks(tree)[at], words) {
			run.Marks = nil
		}
	}
}

func takeMark(at int, words string, held *[]pmdoc.Mark) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		for _, run := range takeRuns(t, onePlaceTextblocks(tree)[at], words) {
			*held, run.Marks = run.Marks, nil
		}
	}
}

func putMark(at int, words string, held *[]pmdoc.Mark) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		for _, run := range takeRuns(t, onePlaceTextblocks(tree)[at], words) {
			run.Marks = slices.Clone(*held)
		}
	}
}

func leaveMarkOn(at int, word string, numbers ...int) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		block := onePlaceTextblocks(tree)[at]
		var marks []pmdoc.Mark
		for _, run := range block.Children {
			if len(run.Marks) > 0 {
				marks, run.Marks = run.Marks, nil
			}
		}
		if marks == nil {
			t.Fatalf("the block %q holds no marked word", pmdoc.TextContent(block))
		}
		var runs []*pmdoc.Node
		rest := block.Children
		for number := 1; ; number++ {
			from := strings.Index(pmdoc.TextContent(&pmdoc.Node{Type: "paragraph", Children: rest}), word)
			if from < 0 {
				break
			}
			before, found := splitRuns(rest, from)
			taken, after := splitRuns(found, len(word))
			if slices.Contains(numbers, number) {
				for _, run := range taken {
					run.Marks = slices.Clone(marks)
				}
			}
			runs, rest = slices.Concat(runs, before, taken), after
		}
		block.Children = slices.Concat(runs, rest)
	}
}

func changeWords(at int, find, with string) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		block := onePlaceTextblocks(tree)[at]
		for _, run := range block.Children {
			if strings.Contains(run.Text, find) {
				run.Text = strings.Replace(run.Text, find, with, 1)
				return
			}
		}
		t.Fatalf("no run of the block %q holds %q", pmdoc.TextContent(block), find)
	}
}
