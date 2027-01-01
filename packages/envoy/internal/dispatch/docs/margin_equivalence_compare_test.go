//go:build testhooks

package docs

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func compareFlow(t *testing.T, sides [2]*equivalenceSide, document *equivalenceDocument, flow equivalenceFlow, ids flowIDs) {
	defer func() {
		for _, side := range sides {
			side.cleanUp(t, ids)
		}
	}()
	if !inParallel(t, "set up", sides, func(t *testing.T, _ int, side *equivalenceSide) {
		side.setUp(t, document, flow, ids)
	}) {
		t.FailNow()
	}
	if flow.corrupt != nil {
		if err := flow.corrupt(context.Background(), sides[0].database, ids.artifact); err != nil {
			t.Fatal(err)
		}
		copyHistory(t, sides[0].database, sides[1].database, ids.artifact)
	}
	history := storedHistory(t, sides[0].database, ids.artifact)
	if other := storedHistory(t, sides[1].database, ids.artifact); !slices.EqualFunc(history, other, historyRow.equal) {
		t.Fatalf("the two sides start the flow from different stored histories (%d and %d rows)", len(history), len(other))
	}
	var observed [2]flowObservation
	inParallel(t, "run", sides, func(t *testing.T, index int, side *equivalenceSide) {
		observed[index] = side.run(t, document, flow, ids, history)
	})
	compareObservations(t, document, observed[0], observed[1])
	for index, side := range sides {
		observed[index].checkFlow(t, document, side.name, flow)
		observed[index].checkRowsAgainstTheProduct(t, document, side.name)
	}
}

func inParallel(t *testing.T, name string, sides [2]*equivalenceSide, run func(*testing.T, int, *equivalenceSide)) bool {
	t.Helper()
	return t.Run(name, func(t *testing.T) {
		var running sync.WaitGroup
		for index, side := range sides {
			running.Go(func() {
				t.Run(side.name, func(t *testing.T) {
					run(t, index, side)
				})
			})
		}
		running.Wait()
	})
}

type flowObservation struct {
	Err        error
	Operations []observedOperation
	Sequences  []int
	Write      *observedWrite
	Rows       []rowEffect
	Anchors    []string
	Text       string
	Blocks     string
	Classes    []string
	Rendering  string
}

type observedError struct {
	Is      []string
	Message string
}

func observeError(err error) *observedError {
	if err == nil {
		return nil
	}
	observed := &observedError{Message: err.Error()}
	for _, sentinel := range []struct {
		name string
		err  error
	}{
		{"ErrDocNewerContent", ErrDocNewerContent},
		{"ErrDocOutsideSchema", ErrDocOutsideSchema},
		{"ErrDocSchema", ErrDocSchema},
		{"ErrDocumentTooLarge", ErrDocumentTooLarge},
		{"websocket.ErrNoChanges", websocket.ErrNoChanges},
	} {
		if errors.Is(err, sentinel.err) {
			observed.Is = append(observed.Is, sentinel.name)
		}
	}
	return observed
}

type observedOperation struct {
	Name      string
	Result    string
	Events    []string
	Refreshed int
	from, to  *int
}

func (observed *flowObservation) readEvents(t *testing.T, appended []model.Event) {
	t.Helper()
	for index := range observed.Operations {
		operation := &observed.Operations[index]
		from, to := *operation.from, *operation.to
		if from < 0 || to < 0 {
			continue
		}
		if from > to || to > len(appended) {
			t.Fatalf("operation %d (%s) appended events [%d:%d] of the %d the write phase appended",
				index, operation.Name, from, to, len(appended))
		}
		for _, event := range appended[from:to] {
			observed.Sequences = append(observed.Sequences, event.Seq)
			event.ID, event.Seq, event.CreatedAt = 0, 0, time.Time{}
			operation.Events = append(operation.Events, encodeObserved(event))
		}
		slices.Sort(operation.Events)
	}
}

type observedWrite struct {
	Cold              bool
	Appended          int
	TreeMarkdown      string
	TreeOffsets       []pmdoc.BlockOffset
	TreeErr           string
	Markdown          string
	Offsets           []pmdoc.BlockOffset
	AnchorsTree       bool
	AnchorsTreeIsTree bool
	Credits           map[string]model.Actor
	CreditedBy        map[string]persistence.Version
	Actor             *model.Actor
	Edited            bool
	Added             map[string]struct{}
	Renamed           map[string]struct{}
	Carried           map[string]model.Actor
}

func observeWrite(write *liveWrite) *observedWrite {
	if write == nil {
		return nil
	}
	var stored renderedTree
	if write.renderingStored {
		stored = write.storedRendering()
	}
	observed := &observedWrite{
		Cold:              write.cold,
		Appended:          len(write.versions),
		Markdown:          stored.markdown,
		Offsets:           stored.offsets,
		AnchorsTree:       write.anchorsTree != nil,
		AnchorsTreeIsTree: write.anchorsTree != nil && write.anchorsTree == stored.tree,
		Credits:           write.credits,
		CreditedBy:        write.creditedBy,
		Actor:             write.actor,
		Edited:            write.edited,
		Added:             write.addedAskBlockIDs,
		Renamed:           write.renamedAskBlockIDs,
		Carried:           write.carriedAskAuthors,
	}
	if stored.tree != nil {
		var err error
		if observed.TreeMarkdown, observed.TreeOffsets, err = documentMarkdownWithOffsets(stored.tree); err != nil {
			observed.TreeErr = err.Error()
		}
	}
	return observed
}

type rowEffect struct {
	ContentChanged bool
	Marks          string
	Markdown       string
	DocumentToken  string
	BlockTokens    map[string]string
	TreeErr        string
	Inserted       []string
	Deleted        []string
}

func (side *equivalenceSide) run(t *testing.T, document *equivalenceDocument, flow equivalenceFlow, ids flowIDs, history []historyRow) flowObservation {
	t.Helper()
	ctx := context.Background()
	var observed flowObservation
	if side.classes == nil {
		t.Fatal("the side has no class recorder")
	}
	side.classes.mu.Lock()
	classesFrom := len(side.classes.classes)
	side.classes.mu.Unlock()

	tx, err := side.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the flow's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := side.service.Join(ctx, tx)
	defer ledger.Discard()
	r := &flowRun{t: t, side: side, document: document, ids: ids, ctx: joined, tx: tx, ledger: ledger, observed: &observed}
	flowErr := flow.run(r)
	observed.Err = flowErr
	write := joinedLiveWrite(joined, ids.artifact)
	observed.Write = observeWrite(write)
	var versions []int64
	var client crdt.ClientID
	if write != nil && flowErr == nil {
		for _, version := range write.versions {
			versions = append(versions, int64(version))
		}
		client = write.clientID
	}
	if flowErr == nil {
		if err := ledger.Commit(ctx); err != nil {
			t.Fatalf("commit the flow: %v", err)
		}
	} else {
		ledger.Discard()
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("roll the refused flow back: %v", err)
		}
	}
	observed.readEvents(t, ledger.events)
	resident := side.service.srv.GetDoc(ids.artifact) != nil
	if resident {
		waitForLandedAppends(t, side.service, ids.artifact)
	}

	observed.Rows = side.rowEffects(t, document, ids.artifact, versions, client, history)
	observed.Anchors = side.anchors(t, ids)
	if markdown, token, err := side.service.TextWithToken(ctx, ids.artifact); err != nil {
		observed.Text = "error: " + err.Error()
	} else {
		observed.Text = token + "\n" + markdown
	}
	if blocks, err := side.service.Blocks(ctx, ids.artifact); err != nil {
		observed.Blocks = "error: " + err.Error()
	} else {
		observed.Blocks = encodeObserved(blocks)
	}

	side.classes.mu.Lock()
	recorded := slices.Clone(side.classes.classes[classesFrom:])
	side.classes.mu.Unlock()
	for _, class := range recorded {
		observed.Classes = append(observed.Classes, fmt.Sprintf("%s: recorded=%t contentChanged=%t durable=%t credited=%t",
			class.origin, class.found, class.contentChanged, class.durable, class.credited))
	}

	if resident {
		kept, fresh := keptAndFreshRendering(t, side.service, ids.artifact)
		if kept != fresh {
			t.Errorf("the room keeps a rendering of %s, not the room's own %s", document.shown(kept), document.shown(fresh))
		}
		observed.Rendering = kept
	}
	return observed
}

func (side *equivalenceSide) rowEffects(t *testing.T, document *equivalenceDocument, artifactID string, versions []int64, client crdt.ClientID, history []historyRow) []rowEffect {
	t.Helper()
	if len(versions) == 0 {
		return nil
	}
	rows, err := side.database.Pool.Query(context.Background(), `
		select version, update, content_changed from doc_updates where artifact_id = $1 and version = any($2) order by version
	`, artifactID, versions)
	if err != nil {
		t.Fatalf("read the flow's rows: %v", err)
	}
	appended, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (historyRow, error) {
		var stored historyRow
		return stored, row.Scan(&stored.version, &stored.update, &stored.contentChanged)
	})
	if err != nil {
		t.Fatalf("read the flow's rows: %v", err)
	}
	if len(appended) != len(versions) {
		t.Fatalf("the transaction appended %d rows, the store holds %d of them", len(versions), len(appended))
	}
	doc := newDocumentCopy()
	for _, row := range history {
		if err := crdt.ApplyUpdateV1(doc, row.update, nil); err != nil {
			t.Fatalf("decode the stored history: %v", err)
		}
	}
	effects := make([]rowEffect, 0, len(appended))
	for _, row := range appended {
		ids, err := crdt.ContentIDsFromUpdateV1(row.update)
		if err != nil {
			t.Fatalf("decode the row at version %d: %v", row.version, err)
		}
		if err := crdt.ApplyUpdateV1(doc, row.update, nil); err != nil {
			t.Fatalf("apply the row at version %d: %v", row.version, err)
		}
		effect := rowEffect{
			ContentChanged: row.contentChanged,
			Inserted:       idRanges(ids.Inserts, client),
			Deleted:        idRanges(ids.Deletes, client),
		}
		marks, err := doc.GetMap(marksMapName).ToJSON()
		if err != nil {
			t.Fatalf("encode the marks map: %s", document.shown(err.Error()))
		}
		effect.Marks = string(marks)
		if err := func() error {
			tree, err := treeOf(doc)
			if err != nil {
				return err
			}
			if effect.Markdown, err = documentMarkdown(tree); err != nil {
				return err
			}
			valid, err := pmdoc.ValidateDocument(tree, "EncodeTokenJSON")
			if err != nil {
				return err
			}
			tokens := documentTokens(valid)
			effect.DocumentToken, effect.BlockTokens = tokens.document, tokens.blocks
			return cmp.Or(tokens.documentErr, tokens.blocksErr)
		}(); err != nil {
			effect.TreeErr = err.Error()
		}
		effects = append(effects, effect)
	}
	return effects
}

func idRanges(set *crdt.IDSet, client crdt.ClientID) []string {
	var ranges []string
	for _, owner := range set.Clients() {
		name := strconv.FormatUint(uint64(owner), 10)
		if owner == client {
			name = "txn"
		}
		for _, run := range set.Ranges(owner) {
			ranges = append(ranges, fmt.Sprintf("%s:%d+%d", name, run.Clock, run.Len))
		}
	}
	slices.Sort(ranges)
	return ranges
}

func (side *equivalenceSide) anchors(t *testing.T, ids flowIDs) []string {
	t.Helper()
	rows, err := side.database.Pool.Query(context.Background(), `
		select id::text || ' resolved=' || resolved::text || ' ' || coalesce(anchor::text, 'unanchored')
		from comments where issue_key = $1 order by id
	`, ids.issue)
	if err != nil {
		t.Fatalf("read the flow's comments: %v", err)
	}
	anchors, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the flow's comments: %v", err)
	}
	return anchors
}

func encodeObserved(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "unencodable: " + err.Error()
	}
	return string(encoded)
}

func compareObservations(t *testing.T, document *equivalenceDocument, margin, whole flowObservation) {
	t.Helper()
	differ := func(what string, left, right any) {
		t.Helper()
		got, want := encodeObserved(left), encodeObserved(right)
		if got == want {
			return
		}
		if document.private {
			t.Errorf("%s differs: the margin write left %d bytes (sha256 %x), the whole-document write %d bytes (sha256 %x)",
				what, len(got), sha256.Sum256([]byte(got)), len(want), sha256.Sum256([]byte(want)))
			return
		}
		at := 0
		for at < min(len(got), len(want)) && got[at] == want[at] {
			at++
		}
		excerpt := func(text string) string {
			return strconv.Quote(text[max(0, at-160):min(len(text), at+160)])
		}
		t.Errorf("%s differs at byte %d:\n  margin write:         %s\n  whole-document write: %s", what, at, excerpt(got), excerpt(want))
	}
	differ("the flow's error", observeError(margin.Err), observeError(whole.Err))
	operationNames := func(observed flowObservation) []string {
		var names []string
		for _, operation := range observed.Operations {
			names = append(names, operation.Name)
		}
		return names
	}
	differ("the operations run", operationNames(margin), operationNames(whole))
	for index := range min(len(margin.Operations), len(whole.Operations)) {
		name := fmt.Sprintf("operation %d (%s)", index, margin.Operations[index].Name)
		differ(name+"'s result", margin.Operations[index].Result, whole.Operations[index].Result)
		differ(name+"'s events", margin.Operations[index].Events, whole.Operations[index].Events)
		differ(name+"'s refreshed anchors", margin.Operations[index].Refreshed, whole.Operations[index].Refreshed)
	}
	sortedSequences := func(sequences []int) []int {
		sorted := slices.Clone(sequences)
		slices.Sort(sorted)
		return sorted
	}
	differ("the events' sequence numbers", sortedSequences(margin.Sequences), sortedSequences(whole.Sequences))
	if margin.Write == nil || whole.Write == nil {
		differ("whether the transaction wrote the document", margin.Write != nil, whole.Write != nil)
	} else {
		left, right := *margin.Write, *whole.Write
		differ("the write's fork's coldness", left.Cold, right.Cold)
		differ("the number of updates the write appended", left.Appended, right.Appended)
		differ("the write's tree's rendering", left.TreeMarkdown, right.TreeMarkdown)
		differ("the write's tree's block offsets", left.TreeOffsets, right.TreeOffsets)
		differ("the write's tree's refusal", left.TreeErr, right.TreeErr)
		differ("the write's markdown", left.Markdown, right.Markdown)
		differ("the write's block offsets", left.Offsets, right.Offsets)
		differ("whether the write's anchors were refreshed against a tree", left.AnchorsTree, right.AnchorsTree)
		differ("whether the write's anchors were refreshed against its tree", left.AnchorsTreeIsTree, right.AnchorsTreeIsTree)
		differ("the write's credits", left.Credits, right.Credits)
		differ("the appends that credited them", left.CreditedBy, right.CreditedBy)
		differ("the write's latest content author", left.Actor, right.Actor)
		differ("whether the write made a content change", left.Edited, right.Edited)
		differ("the ask blocks the write added", left.Added, right.Added)
		differ("the ask blocks the write renamed", left.Renamed, right.Renamed)
		differ("the ask authors the write carried", left.Carried, right.Carried)
	}
	differ("the number of rows the transaction appended", len(margin.Rows), len(whole.Rows))
	for index := range min(len(margin.Rows), len(whole.Rows)) {
		left, right := margin.Rows[index], whole.Rows[index]
		row := fmt.Sprintf("appended row %d", index)
		differ(row+"'s content_changed", left.ContentChanged, right.ContentChanged)
		differ(row+"'s marks map", left.Marks, right.Marks)
		differ(row+"'s markdown", left.Markdown, right.Markdown)
		differ(row+"'s document token", left.DocumentToken, right.DocumentToken)
		differ(row+"'s block tokens", left.BlockTokens, right.BlockTokens)
		differ(row+"'s tree refusal", left.TreeErr, right.TreeErr)
		differ(row+"'s inserted ids", left.Inserted, right.Inserted)
		differ(row+"'s delete set", left.Deleted, right.Deleted)
	}
	differ("the comments' anchors", margin.Anchors, whole.Anchors)
	differ("the text and document token after the flow", margin.Text, whole.Text)
	differ("the blocks after the flow", margin.Blocks, whole.Blocks)
	differ("the classes the room recorded", margin.Classes, whole.Classes)
	differ("the rendering the room keeps", margin.Rendering, whole.Rendering)
}

// checkRowsAgainstTheProduct checks the document rowEffects rebuilds from the stored rows against
// what the product holds after the flow. compareObservations compares one side with the other, so
// it cannot see a fault that rowEffects makes on both sides alike; this check can, because neither
// value it reads comes from the stored rows that rowEffects decodes. The write's markdown is the
// product's own rendering of the fork it wrote, and the comments are the rows the product recorded
// for the flow's marks. Only the last row is checked: the product keeps no value for the document at
// an earlier row's point, and its reads load the document's head.
func (observed flowObservation) checkRowsAgainstTheProduct(t *testing.T, document *equivalenceDocument, side string) {
	if len(observed.Rows) == 0 {
		return
	}
	last := observed.Rows[len(observed.Rows)-1]
	if observed.Write == nil {
		t.Errorf("the %s's transaction appended %d rows and kept no write, so its rows have no rendering to check", side, len(observed.Rows))
	} else if last.Markdown != observed.Write.Markdown {
		t.Errorf("the %s's stored rows rebuild a document apart from the write's own rendering: %s", side,
			document.difference("the rows", last.Markdown, "the write", observed.Write.Markdown))
	}
	recorded, err := anchoredComments(observed.Anchors)
	if err != nil {
		t.Errorf("read the %s's comments: %v", side, err)
		return
	}
	if len(recorded) == 0 {
		t.Errorf("the %s's flow recorded no anchored comment, so its rows' marks have nothing to check", side)
		return
	}
	var marks map[string]struct {
		Resolved bool `json:"resolved"`
	}
	if err := json.Unmarshal([]byte(last.Marks), &marks); err != nil {
		t.Errorf("decode the %s's marks map: %v", side, err)
		return
	}
	held := make(map[string]bool, len(marks))
	for id, mark := range marks {
		held[id] = mark.Resolved
	}
	if !maps.Equal(held, recorded) {
		t.Errorf("the %s's stored rows rebuild marks apart from the comments the product recorded: %s", side,
			document.difference("the rows", encodeObserved(held), "the comments", encodeObserved(recorded)))
	}
}

// anchoredComments reads the anchors observed from the comments table into each anchored comment's
// mark id and whether the comment is resolved. A comment without an anchor holds no mark of its own.
func anchoredComments(anchors []string) (map[string]bool, error) {
	recorded := make(map[string]bool, len(anchors))
	for _, row := range anchors {
		_, rest, found := strings.Cut(row, " resolved=")
		resolved, anchor, spaced := strings.Cut(rest, " ")
		if !found || !spaced || (resolved != "true" && resolved != "false") {
			return nil, fmt.Errorf("the comment row %q is not <id> resolved=<bool> <anchor>", row)
		}
		if anchor == "unanchored" {
			continue
		}
		var mark struct {
			MarkID string `json:"mark_id"`
		}
		if err := json.Unmarshal([]byte(anchor), &mark); err != nil || mark.MarkID == "" {
			return nil, fmt.Errorf("the comment row %q holds no mark id: %v", row, err)
		}
		recorded[mark.MarkID] = resolved == "true"
	}
	return recorded, nil
}

// difference shows where two texts first differ. A private document's texts show as their length and
// digest alone.
func (d *equivalenceDocument) difference(gotName, got, wantName, want string) string {
	if d.private {
		return fmt.Sprintf("%s hold %d bytes (sha256 %x), %s %d bytes (sha256 %x)",
			gotName, len(got), sha256.Sum256([]byte(got)), wantName, len(want), sha256.Sum256([]byte(want)))
	}
	at := 0
	for at < min(len(got), len(want)) && got[at] == want[at] {
		at++
	}
	excerpt := func(text string) string {
		return strconv.Quote(text[max(0, at-160):min(len(text), at+160)])
	}
	return fmt.Sprintf("they differ at byte %d:\n  %s: %s\n  %s: %s", at, gotName, excerpt(got), wantName, excerpt(want))
}

func (observed flowObservation) checkFlow(t *testing.T, document *equivalenceDocument, side string, flow equivalenceFlow) {
	t.Helper()
	switch {
	case flow.wantErr == nil && observed.Err != nil:
		t.Errorf("the %s's flow failed (%s), so it compares no write", side, document.shown(observed.Err.Error()))
	case flow.wantErr != nil && observed.Err == nil:
		t.Errorf("the %s's flow committed, want the refusal %v", side, flow.wantErr)
	case flow.wantErr != nil && !errors.Is(observed.Err, flow.wantErr):
		t.Errorf("the %s's flow ended in %s, want the refusal %v", side, document.shown(observed.Err.Error()), flow.wantErr)
	}
	for _, name := range flow.refreshing {
		refreshed := 0
		for _, operation := range observed.Operations {
			if operation.Name == name {
				refreshed += operation.Refreshed
			}
		}
		if refreshed == 0 {
			t.Errorf("the %s's %s refreshed no anchor, so the flow does not test the refresh", side, name)
		}
	}
}
