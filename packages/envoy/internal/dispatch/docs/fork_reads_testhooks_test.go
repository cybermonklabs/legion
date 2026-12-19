//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	ygws "github.com/reearth/ygo/provider/websocket"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A MarkQuote reads the fork twice - before its write, and once after it, the tree the write is
// weighed and versioned with and its anchor is read off - and a version later in its transaction
// reads it no more. What it answers is what the committed document's mark anchors to: in a list
// item, a table cell or a callout, the nested block holding the quote; across top-level siblings,
// no block. A refusal leaves no rendering its fork disagrees with, and a version after it takes the
// rendering only where the write kept it: a mark the growth weigh refuses drops the fork with its
// rendering, a mark already written is no change and keeps both, and a document outside the
// schema answers its own refusal, which a read of it answers too.
func TestForkReadsAMarkQuoteAnswersItsAnchorAndAVersionAfterItReusesItsRendering(t *testing.T) {
	t.Parallel()
	service, artifactID := newForkReadsRoom(t)
	checks := checkRenderings(service)
	topLevel := map[string]bool{}
	for _, block := range persistedProofTree(t, service.store, artifactID).Children {
		if id := block.ID(); id != "" {
			topLevel[id] = true
		}
	}
	anchors := map[string][]struct {
		name, quote string
		nested      bool
	}{
		"warm": {
			{"a list item", "Bullet 3 alpha names one requirement", true},
			{"a table cell", "Area 7", true},
			{"a callout", "Callout 5 holds a note", true},
			{"top-level siblings", "subject at hand. Bullet 4 alpha", false},
		},
		"cold": {
			{"a list item", "Bullet 6 alpha names one requirement", true},
			{"a table cell", "Area 9", true},
			{"a callout", "Callout 10 holds a note", true},
			{"top-level siblings", "subject at hand. Bullet 8 alpha", false},
		},
	}
	for _, mode := range forkReadsModes {
		for index, anchor := range anchors[mode.name] {
			t.Run(mode.name+"/"+anchor.name, func(t *testing.T) {
				mode.prepare(t, service, artifactID)
				id := fmt.Sprintf("c-%s-%d", mode.name, index)
				var anchored Anchored
				var version int
				if err := joinedWrite(service, func(ctx context.Context) error {
					base := readForkReads(service)
					var err error
					if anchored, err = service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: id, By: reuseAlice}, anchor.quote, nil); err != nil {
						return err
					}
					requireForkReads(t, "MarkQuote", readForkReads(service).minus(base), forkReads{read: 2})
					if problem := renderingProblem(mode.requireForkedAs(t, ctx, artifactID)); problem != "" {
						t.Errorf("after MarkQuote: %s", problem)
					}
					base = readForkReads(service)
					snapshot, err := service.SnapshotVersion(ctx, artifactID, reuseAlice)
					if err != nil {
						return err
					}
					version = snapshot.Version.Number
					requireForkReads(t, "SnapshotVersion after MarkQuote", readForkReads(service).minus(base), forkReads{renderingReused: 1})
					return nil
				}); err != nil {
					t.Fatalf("mark %q: %v", anchor.quote, err)
				}
				checks.requireNoRenderingFailures(t)
				committed := persistedProofTree(t, service.store, artifactID)
				if want := committedAnchor(t, committed, MarkComment, id); anchored != want {
					t.Errorf("MarkQuote answered %+v, the committed mark anchors to %+v", anchored, want)
				}
				if anchored.Quote != anchor.quote {
					t.Errorf("MarkQuote answered the quote %q, want %q", anchored.Quote, anchor.quote)
				}
				switch {
				case anchor.nested && (anchored.BlockID == "" || topLevel[anchored.BlockID]):
					t.Errorf("a quote inside %s anchors to block %q, want the nested block holding it", anchor.name, anchored.BlockID)
				case !anchor.nested && anchored.BlockID != "":
					t.Errorf("a quote across top-level siblings anchors to block %q, want none", anchored.BlockID)
				}
				requireVersionIsTheCommittedDocument(t, service, artifactID, version)
			})
		}
	}

	// Each refusal is the transaction's second MarkQuote, after one that wrote its mark and left
	// the write a rendering, and a version follows it in the same transaction, which commits.
	heavy := model.Actor{Kind: "session", ID: "s" + strings.Repeat("a", maxAnchorBytes)}
	for _, mode := range forkReadsModes {
		for index, refusal := range []struct {
			name string
			mark MarkSpec
			// same marks the first quote again rather than the refusal's own.
			same bool
			// refused judges the refusal's error.
			refused func(t *testing.T, err error)
			reads   forkReads
			// abandoned is a refused write that changed the fork, which is dropped with its
			// rendering; any other keeps both, and the version takes the rendering.
			abandoned bool
		}{
			{
				name: "a mark the growth weigh refuses",
				mark: MarkSpec{Kind: MarkComment, ID: "c-heavy", By: heavy},
				refused: func(t *testing.T, err error) {
					if !errors.Is(err, ErrDocumentTooLarge) {
						t.Errorf("got %v, want the growth refusal (ErrDocumentTooLarge)", err)
					}
				},
				reads:     forkReads{read: 2},
				abandoned: true,
			},
			{
				name: "a mark already written",
				same: true,
				refused: func(t *testing.T, err error) {
					if !errors.Is(err, ygws.ErrNoChanges) {
						t.Errorf("got %v, want websocket.ErrNoChanges", err)
					}
				},
				reads: forkReads{read: 1},
			},
		} {
			t.Run(mode.name+"/"+refusal.name, func(t *testing.T) {
				mode.prepare(t, service, artifactID)
				first := MarkSpec{Kind: MarkComment, ID: fmt.Sprintf("c-%s-first-%d", mode.name, index), By: reuseAlice}
				// Steps 11 and 12 for the warm write, 21 and 22 for the cold one: each quote unique.
				section := 11 + index
				if mode.cold {
					section += 10
				}
				firstQuote := fmt.Sprintf("Step %d one is taken first", section)
				quote, mark := fmt.Sprintf("Step %d two is taken next", section), refusal.mark
				if refusal.same {
					quote, mark = firstQuote, first
				}
				var version int
				if err := joinedWrite(service, func(ctx context.Context) error {
					if _, err := service.MarkQuote(ctx, artifactID, first, firstQuote, nil); err != nil {
						return fmt.Errorf("the first mark: %w", err)
					}
					write := mode.requireForkedAs(t, ctx, artifactID)
					if write.tree == nil {
						t.Fatal("the first mark left the write no rendering")
					}
					base := readForkReads(service)
					anchored, err := service.MarkQuote(ctx, artifactID, mark, quote, nil)
					if err == nil {
						t.Fatalf("the refused mark was taken: %+v", anchored)
					}
					refusal.refused(t, err)
					if anchored != (Anchored{}) {
						t.Errorf("a refused MarkQuote answered %+v, want nothing", anchored)
					}
					requireForkReads(t, "the refused MarkQuote", readForkReads(service).minus(base), refusal.reads)
					if problem := renderingProblem(write); problem != "" {
						t.Errorf("after the refusal: %s", problem)
					}
					if refusal.abandoned != (write.fork == nil) || refusal.abandoned != (write.tree == nil) {
						t.Errorf("after the refusal the write holds a fork = %t and a rendering = %t, want both %t", write.fork != nil, write.tree != nil, !refusal.abandoned)
					}
					base = readForkReads(service)
					snapshot, err := service.SnapshotVersion(ctx, artifactID, reuseAlice)
					if err != nil {
						return err
					}
					version = snapshot.Version.Number
					want := forkReads{renderingReused: 1}
					if refusal.abandoned {
						want = forkReads{read: 1}
					}
					requireForkReads(t, "SnapshotVersion after the refusal", readForkReads(service).minus(base), want)
					return nil
				}); err != nil {
					t.Fatalf("commit the transaction: %v", err)
				}
				checks.requireNoRenderingFailures(t)
				committed := persistedProofTree(t, service.store, artifactID)
				committedAnchor(t, committed, MarkComment, first.ID)
				if _, _, found := pmdoc.FindMark(committed, string(MarkComment), "c-heavy"); found {
					t.Error("the committed document holds the refused mark")
				}
				requireVersionIsTheCommittedDocument(t, service, artifactID, version)
			})
		}
	}

	// A document outside the schema - one the reader refuses, or only the renderer - answers the
	// refusal of the tree the write started from, the one a read of the document answers.
	readerRefused := func(t *testing.T) (string, string) {
		id := createDocument(t, service.store, "")
		seedServiceText(t, service, id, "Readable text.\n")
		writeSchemaInvalidElement(t, service, id)
		return id, "Readable"
	}
	rendererRefused := func(t *testing.T) (string, string) {
		id := createDocument(t, service.store, "")
		if err := AppendRenderOnlySchemaViolationForTest(context.Background(), service.store, id); err != nil {
			t.Fatal(err)
		}
		return id, "Unreadable"
	}
	mark := MarkSpec{Kind: MarkComment, ID: "c-outside", By: reuseAlice}
	for _, mode := range forkReadsModes {
		for _, outside := range []struct {
			name     string
			document func(t *testing.T) (string, string)
			reads    forkReads
			// abandoned is a refused write that changed the fork, which is dropped.
			abandoned bool
		}{
			{"the reader refuses it", readerRefused, forkReads{read: 1}, false},
			{"only the renderer refuses it", rendererRefused, forkReads{read: 2}, true},
		} {
			t.Run(mode.name+"/outside the schema/"+outside.name, func(t *testing.T) {
				document, quote := outside.document(t)
				mode.prepare(t, service, document)
				_, readErr := service.Text(context.Background(), document)
				var readRefusal *OutsideSchemaError
				if !errors.As(readErr, &readRefusal) {
					t.Fatalf("a read of the document answered %v, want an OutsideSchemaError", readErr)
				}
				err := joinedWrite(service, func(ctx context.Context) error {
					base := readForkReads(service)
					_, err := service.MarkQuote(ctx, document, mark, quote, nil)
					requireForkReads(t, "MarkQuote", readForkReads(service).minus(base), outside.reads)
					write := mode.requireForkedAs(t, ctx, document)
					if problem := renderingProblem(write); problem != "" {
						t.Errorf("after the refusal: %s", problem)
					}
					if write.tree != nil || outside.abandoned != (write.fork == nil) {
						t.Errorf("after the refusal the write holds a rendering = %t and a fork = %t, want no rendering and a fork = %t", write.tree != nil, write.fork != nil, !outside.abandoned)
					}
					return err
				})
				var refusal *OutsideSchemaError
				if !errors.As(err, &refusal) || !errors.Is(err, ErrDocOutsideSchema) || err.Error() != readErr.Error() {
					t.Errorf("got %v, want the document's own refusal, as a read answers it: %v", err, readErr)
				}
				checks.requireNoRenderingFailures(t)
			})
		}
	}
}

// Every rendering a write hands on - to a margin write (applyMargin), to a read joined to its
// transaction (docTree), to a version (capture), at each fork read, and at its commit, which
// hands the fork to the room's shadow - is a fresh read and render of its fork, in each
// transaction the API runs: an anchored comment, a suggestion, an edit and its version, an
// accept, and a transaction a browser commits under, whose fork stands where its one read left
// it, so every rendering after that commit is still reused, whether the room stores the browser's
// commit before the write's publish or after it. Each version records the state its own
// transaction wrote.
func TestForkReadsEveryReuseOfAWritesRenderingDescribesItsFork(t *testing.T) {
	t.Parallel()
	service, artifactID := newForkReadsRoom(t)
	checks := checkRenderings(service)
	markQuote := func(kind MarkKind, id, quote string) forkStep {
		return forkStep{
			name: "MarkQuote " + quote,
			run: func(ctx context.Context) error {
				_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: kind, ID: id, By: reuseAlice}, quote, nil)
				return err
			},
			reads: forkReads{read: 2},
			sites: map[string]int{"fork": 1},
		}
	}
	// version is SnapshotVersion, or NamedVersion when named, which records its number in number;
	// reused is whether it takes the write's rendering.
	version := func(number *int, named, reused bool) forkStep {
		step := forkStep{name: "SnapshotVersion", reads: forkReads{read: 1}, sites: map[string]int{"fork": 1}}
		if named {
			step.name = "NamedVersion"
		}
		if reused {
			step.reads, step.sites = forkReads{renderingReused: 1}, map[string]int{"fork": 1, "capture": 1}
		}
		step.run = func(ctx context.Context) error {
			var result VersionResult
			var err error
			if named {
				result, err = service.NamedVersion(ctx, artifactID, "Accepted the suggestion", reuseAlice)
			} else {
				result, err = service.SnapshotVersion(ctx, artifactID, reuseAlice)
			}
			*number = result.Version.Number
			return err
		}
		return step
	}
	// suggestionKind is SuggestionKind, which must answer replace; joined is whether the
	// transaction has a write by then, and reused whether it takes that write's rendering.
	suggestionKind := func(id string, joined, reused bool) forkStep {
		step := forkStep{name: "SuggestionKind", sites: map[string]int{}}
		switch {
		case reused:
			step.reads, step.sites = forkReads{renderingReused: 1}, map[string]int{"fork": 1, "docTree": 1}
		case joined:
			step.reads, step.sites = forkReads{read: 1}, map[string]int{"fork": 1}
		}
		step.run = func(ctx context.Context) error {
			kind, err := service.SuggestionKind(ctx, artifactID, id)
			if err == nil && kind != "replace" {
				return fmt.Errorf("the suggestion's kind is %q, want replace", kind)
			}
			return err
		}
		return step
	}
	// projectMark is ProjectMark after a write in the same transaction, whose rendering its margin
	// write takes in place of reading the fork (applyMargin).
	projectMark := func(id string, record MarkRecord) forkStep {
		return forkStep{
			name:  "ProjectMark",
			run:   func(ctx context.Context) error { return service.ProjectMark(ctx, artifactID, id, record, reuseAlice) },
			reads: forkReads{renderingReused: 1},
			sites: map[string]int{"fork": 1, "margin": 1},
		}
	}
	comment := MarkRecord{Kind: "comment", By: "user:alice", CreatedAt: "2026-10-28T00:00:00Z", Text: "note", Replies: []MarkReply{}}
	suggestion := func(content, status string) MarkRecord {
		return MarkRecord{Kind: "replace", By: "user:alice", CreatedAt: "2026-10-28T00:00:00Z", Replies: []MarkReply{}, Content: content, Status: status}
	}

	for _, mode := range forkReadsModes {
		// Steps 41 and 42 for the warm transactions, 51 and 52 for the cold ones.
		section := 41
		if mode.cold {
			section = 51
		}
		t.Run(mode.name+"/an anchored comment", func(t *testing.T) {
			var number int
			id := "c-flow-" + mode.name
			runForkSteps(t, service, artifactID, checks, mode,
				markQuote(MarkComment, id, fmt.Sprintf("Step %d one is taken first", section)),
				version(&number, false, true),
				projectMark(id, comment),
			)
			requireVersionIsTheCommittedDocument(t, service, artifactID, number)
		})
		t.Run(mode.name+"/a suggestion", func(t *testing.T) {
			var number int
			id := "s-flow-" + mode.name
			runForkSteps(t, service, artifactID, checks, mode,
				markQuote(MarkSuggestion, id, fmt.Sprintf("Step %d two is taken next", section)),
				version(&number, false, true),
				suggestionKind(id, true, true),
				projectMark(id, suggestion("taken later", "pending")),
			)
			requireVersionIsTheCommittedDocument(t, service, artifactID, number)
		})
		t.Run(mode.name+"/an edit and its version", func(t *testing.T) {
			var number int
			find := fmt.Sprintf("Step %d one is taken first", section+1)
			runForkSteps(t, service, artifactID, checks, mode,
				forkStep{
					name:  "ApplyOps",
					run:   applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: find, With: find + " and again"}),
					reads: forkReads{read: 2},
					sites: map[string]int{"fork": 1},
				},
				version(&number, false, true),
			)
			if fresh := requireVersionIsTheCommittedDocument(t, service, artifactID, number); !strings.Contains(fresh, find+" and again") {
				t.Error("the committed document does not hold the edit")
			}
		})
	}

	// An accept loads the room for the projection kind it reads first, so it runs warm whatever
	// held the document before.
	t.Run("warm/an accept", func(t *testing.T) {
		const id = "s-accept"
		quote := "Step 43 two is taken next"
		if err := joinedWrite(service, func(ctx context.Context) error {
			if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkSuggestion, ID: id, By: reuseBob}, quote, nil); err != nil {
				return err
			}
			return service.ProjectMark(ctx, artifactID, id, suggestion("Step 43 two is taken last", "pending"), reuseBob)
		}); err != nil {
			t.Fatalf("suggest: %v", err)
		}
		checks.requireNoRenderingFailures(t)
		var number int
		runForkSteps(t, service, artifactID, checks, forkReadsModes[0],
			suggestionKind(id, false, false),
			forkStep{
				name: "AcceptSuggestion",
				run: func(ctx context.Context) error {
					return service.AcceptSuggestion(ctx, artifactID, id, "Step 43 two is taken last", reuseAlice)
				},
				reads: forkReads{read: 2},
				sites: map[string]int{"fork": 1},
			},
			projectMark(id, suggestion("Step 43 two is taken last", "accepted")),
			version(&number, true, true),
		)
		if fresh := requireVersionIsTheCommittedDocument(t, service, artifactID, number); !strings.Contains(fresh, "Step 43 two is taken last") || strings.Contains(fresh, quote) {
			t.Error("the committed document does not hold the accepted replacement")
		}
	})

	// A browser's commit between two operations never reaches the fork: the transaction read the
	// room once, and its fork stands at that read, so the rendering the first operation left still
	// describes it and the reads after the commit take it. The version is the write's own state,
	// which the browser's edit is not in - it is stored after the write and versioned by the
	// settlement that follows - while the committed document holds both. section is the section
	// the row quotes and edits, id its suggestion's.
	browserCommitBetweenOperations := func(t *testing.T, section int, id string) {
		t.Helper()
		edited, editedTo := fmt.Sprintf("Paragraph %d opens", section), fmt.Sprintf("Paragraph %d then opens", section)
		var number int
		runForkSteps(t, service, artifactID, checks, forkReadsModes[0],
			markQuote(MarkSuggestion, id, fmt.Sprintf("Step %d one is taken first", section)),
			forkStep{
				name: "a browser's edit",
				run: func(context.Context) error {
					editAsConnectedPeer(t, service, artifactID, 2, reuseBob, replaceRun(edited, editedTo))
					return nil
				},
				sites: map[string]int{},
			},
			suggestionKind(id, true, true),
			version(&number, false, true),
		)
		waitForLandedAppends(t, service, artifactID)
		fresh, err := documentMarkdown(persistedProofTree(t, service.store, artifactID))
		if err != nil {
			t.Fatalf("render the committed document: %v", err)
		}
		if !strings.Contains(fresh, editedTo) {
			t.Error("the committed document does not hold the browser's edit")
		}
		// The write's own state is the committed document with the browser's edit taken back out.
		want := strings.Replace(fresh, editedTo, edited, 1)
		if stored := versionMarkdown(t, service.store, artifactID, number); stored != want {
			t.Errorf("version %d records %d bytes of markdown, not the %d bytes the write's own state renders to", number, len(stored), len(want))
		}
	}
	t.Run("warm/a browser commit between operations", func(t *testing.T) {
		browserCommitBetweenOperations(t, 44, "s-moved")
	})
	// The room stores the browser's commit only once the write's commit drops the document's
	// advisory lock, which the transaction holds from its read to its end, and it measures that
	// commit on the room's shadow, whose document is the write's fork (roomShadow.measure): from
	// the write's commit on, the fork can come to hold more than the write. Here the publish is
	// held after the commit (PauseAfterCommit) until the room has stored the browser's commit and
	// the fork holds its text, the order envoy-go-race-docs job 138988277423 met by chance; the
	// write's rendering, checked as the commit hands the fork on, still describes the write's own
	// state, as its version does.
	t.Run("warm/a browser commit the room stores before the publish", func(t *testing.T) {
		const section = 45
		if err := service.ArmLiveWritePause(artifactID, PauseAfterCommit); err != nil {
			t.Fatalf("arm the pause after the commit: %v", err)
		}
		stored := make(chan error, 1)
		go func(wait time.Duration) {
			stored <- storeBeforePublish(service, artifactID, fmt.Sprintf("Paragraph %d then opens", section), wait)
		}(roomWait(t))
		browserCommitBetweenOperations(t, section, "s-stored")
		if err := <-stored; err != nil {
			t.Fatalf("the room did not store the browser's update before the write's publish, so nothing here is tested: %v", err)
		}
	})
}

// storeBeforePublish holds the write of artifactID that parks after its commit
// (PauseAfterCommit) until the room has stored every update it took - the browser's commit the
// transaction's advisory lock held back - and lets it go on. It fails unless the write parked,
// the room's appends landed meanwhile, and the room's shadow, the write's fork, holds text by then
// (roomShadow.measure): the order the caller exists to make.
func storeBeforePublish(service *Service, artifactID, text string, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	err := service.AwaitLiveWriteParked(ctx, artifactID, PauseAfterCommit)
	if err == nil {
		err = service.waitForPendingUpdates(ctx, artifactID)
	}
	if err == nil {
		err = service.waitForDurableAppends(ctx, artifactID)
	}
	if err == nil {
		err = shadowHolds(service, artifactID, text)
	}
	if _, releaseErr := service.ReleaseLiveWritePause(artifactID, PauseAfterCommit); err == nil {
		err = releaseErr
	}
	return err
}

// newForkReadsRoom is a service whose settlement waits an hour, holding forkReadsDocument in a
// room one browser edit has written to, durable. Its test hooks are on, so a case can hold a
// write at a pause point (ArmLiveWritePause); a hook nothing arms changes nothing.
func newForkReadsRoom(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.hooks = newTestHooks(TestHooks{Enabled: true})
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, forkReadsDocument())
	editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "carol"}, replaceRun("Paragraph 0 opens", "Paragraph 0 first opens"))
	waitForLandedAppends(t, service, artifactID)
	return service, artifactID
}
