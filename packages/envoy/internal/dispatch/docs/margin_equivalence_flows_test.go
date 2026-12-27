package docs

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type equivalenceFlow struct {
	name       string
	corrupt    func(context.Context, *store.Store, string) error
	wantErr    error
	refreshing []string
	run        func(*flowRun) error
}

func oversizedMarginBody() string {
	return strings.Repeat("A margin record past its bound. ", maxMarginRecordBytes/32+8)
}

func anchoredCommentFlows() []equivalenceFlow {
	longBody := oversizedMarginBody()
	return []equivalenceFlow{
		{name: "an anchored comment", refreshing: []string{"MarkQuote"}, run: func(r *flowRun) error {
			return r.anchoredComment("A new comment on this sentence.", false)
		}},
		{name: "an anchored comment beside a browser edit", refreshing: []string{"MarkQuote"}, run: func(r *flowRun) error {
			return r.anchoredComment("A new comment written while a browser edits.", true)
		}},
		{name: "an anchored comment past the record bound", wantErr: ErrDocumentTooLarge, refreshing: []string{"MarkQuote"}, run: func(r *flowRun) error {
			return r.anchoredComment(longBody, false)
		}},
	}
}

func existingCommentFlows() []equivalenceFlow {
	longBody := oversizedMarginBody()
	return []equivalenceFlow{
		{name: "a reply", refreshing: []string{"ProjectMark"}, run: func(r *flowRun) error {
			return r.reply("A reply to the seeded comment.")
		}},
		{name: "a resolve", refreshing: []string{"ProjectMark"}, run: (*flowRun).resolve},
		{name: "a reopen", refreshing: []string{"ProjectMark"}, run: (*flowRun).reopen},
		{name: "an accepted suggestion", refreshing: []string{"AcceptSuggestion"}, run: (*flowRun).accept},
		{name: "a reply past the record bound", wantErr: ErrDocumentTooLarge, run: func(r *flowRun) error {
			return r.reply(longBody)
		}},
	}
}

func invalidSchemaMarginFlows() []equivalenceFlow {
	flows := make([]equivalenceFlow, 0, len(OutsideSchemaCorruptionsForTest)+1)
	for _, corruption := range OutsideSchemaCorruptionsForTest {
		flows = append(flows, equivalenceFlow{
			name: "a reply on " + corruption.Name, corrupt: corruption.Corrupt, wantErr: ErrDocSchema,
			run: func(r *flowRun) error { return r.reply("A reply to the seeded comment.") },
		})
	}
	flows = append(flows, equivalenceFlow{
		name:    "a reply on a mark this build does not know",
		corrupt: appendTextMark(crdt.Attributes{"unknown": map[string]any{}}),
		wantErr: ErrDocNewerContent,
		run:     func(r *flowRun) error { return r.reply("A reply to the seeded comment.") },
	})
	return flows
}

type marginPath string

const (
	reusedRendering marginPath = "reused the rendering its transaction kept"
	readRendering   marginPath = "read and rendered the document"
)

type flowRun struct {
	t            *testing.T
	side         *equivalenceSide
	document     *equivalenceDocument
	ids          flowIDs
	ctx          context.Context
	tx           pgx.Tx
	ledger       *Ledger
	observed     *flowObservation
	marginWrites int
	// clients are the authors witnessed as each operation records its own updates, before a
	// later operation can rebuild the stored state and rotate write.clientID.
	clients  []crdt.ClientID
	appended int
}

func (r *flowRun) operation(name string, call func() (any, error)) error {
	operation := observedOperation{Name: name, from: r.eventBoundary()}
	refreshed := r.side.refreshes.Load()
	result, err := call()
	if write := joinedLiveWrite(r.ctx, r.ids.artifact); err == nil && write != nil && len(write.updates) > r.appended {
		client := write.clientID
		for _, update := range write.updates[r.appended:] {
			ids, decodeErr := crdt.ContentIDsFromUpdateV1(update)
			if decodeErr != nil {
				r.t.Fatalf("%s: decode its own update: %v", name, decodeErr)
			}
			if authors := ids.Inserts.Clients(); len(authors) > 0 && (len(authors) != 1 || authors[0] != client) {
				r.t.Fatalf("%s: update authors %v, want its observed writer %d", name, authors, client)
			}
		}
		if !slices.Contains(r.clients, client) {
			r.clients = append(r.clients, client)
		}
		r.appended = len(write.updates)
	}
	operation.Result = encodeObserved(result)
	operation.Refreshed = int(r.side.refreshes.Load() - refreshed)
	operation.to = r.eventBoundary()
	r.observed.Operations = append(r.observed.Operations, operation)
	return err
}

func (r *flowRun) eventBoundary() *int {
	at := -1
	if err := r.ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", `select 1`).Exec(func(pgconn.CommandTag) error {
			at = len(r.ledger.events)
			return nil
		})
		return nil
	}); err != nil {
		r.t.Fatalf("queue an event boundary: %v", err)
	}
	return &at
}

func (r *flowRun) project(markID string, record MarkRecord, path marginPath) error {
	return r.operation("ProjectMark", func() (any, error) {
		var kept *pmdoc.SparseDocument
		if write := joinedLiveWrite(r.ctx, r.ids.artifact); write != nil {
			kept = write.tree
		}
		err := r.side.write(r.ctx, r.side.service, r.ids.artifact, markID, record, flowActor)
		if err != nil {
			return nil, err
		}
		r.marginWrites++
		if r.side.margin {
			took := readRendering
			if kept != nil && joinedLiveWrite(r.ctx, r.ids.artifact).tree == kept {
				took = reusedRendering
			}
			if took != path {
				r.t.Errorf("the margin write %s, want it to have %s", took, path)
			}
		}
		return nil, nil
	})
}

func (r *flowRun) anchoredComment(body string, lateEdit bool) error {
	var anchored Anchored
	if err := r.operation("MarkQuote", func() (any, error) {
		var err error
		anchored, err = r.side.service.MarkQuote(r.ctx, r.ids.artifact, MarkSpec{Kind: MarkComment, ID: newCommentID, By: flowActor}, r.document.newQuote, nil)
		return anchored, err
	}); err != nil {
		return err
	}
	var snapshot VersionResult
	if err := r.operation("SnapshotVersion", func() (any, error) {
		var err error
		snapshot, err = r.side.service.SnapshotVersion(r.ctx, r.ids.artifact, flowActor)
		return comparableVersion(snapshot), err
	}); err != nil {
		return err
	}
	anchor := model.Anchor{ArtifactID: r.ids.artifact, MarkID: newCommentID, Version: snapshot.Version.Number, Quote: anchored.Quote}
	if anchored.BlockID != "" {
		anchor.BlockID = new(anchored.BlockID)
	}
	if err := insertComment(r.ctx, r.tx, r.ids, newCommentID, nil, flowActor, body, &anchor, nil, nil, nil, flowAt); err != nil {
		return err
	}
	if lateEdit {
		r.side.applyBrowserEdit(r.t, r.ids.artifact, r.document.lateEdit, lateEditor)
	}
	return r.project(newCommentID, MarkRecord{
		Kind: "comment", By: ActorRef(flowActor), CreatedAt: flowAt.Format(time.RFC3339Nano), Text: body, Replies: []MarkReply{},
	}, reusedRendering)
}

func (r *flowRun) reply(body string) error {
	root := r.document.anchors[replyRoot]
	if err := insertComment(r.ctx, r.tx, r.ids, replyCommentID, &root.id, flowActor, body, nil, nil, nil, nil, repliedAt); err != nil {
		return err
	}
	record := root.record()
	record.Replies = []MarkReply{{By: ActorRef(flowActor), Text: body, At: repliedAt.Format(time.RFC3339Nano)}}
	return r.project(root.id, record, readRendering)
}

func (r *flowRun) resolve() error {
	target := r.document.anchors[resolveTarget]
	if err := r.setResolved(target.id, true); err != nil {
		return err
	}
	record := target.record()
	record.Resolved = true
	return r.project(target.id, record, readRendering)
}

func (r *flowRun) reopen() error {
	target := r.document.anchors[reopenTarget]
	if err := r.setResolved(target.id, false); err != nil {
		return err
	}
	record := target.record()
	record.Resolved = false
	return r.project(target.id, record, readRendering)
}

func (r *flowRun) setResolved(id string, resolved bool) error {
	if resolved {
		resolver, err := json.Marshal(flowActor)
		if err != nil {
			return err
		}
		_, err = r.tx.Exec(r.ctx, `update comments set resolved = true, resolved_by = $2, resolved_at = $3 where id = $1`, id, resolver, flowAt)
		return err
	}
	_, err := r.tx.Exec(r.ctx, `update comments set resolved = false, resolved_by = null, resolved_at = null where id = $1`, id)
	return err
}

func (r *flowRun) accept() error {
	target := r.document.anchors[suggestionAnchor]
	var kind string
	if err := r.operation("SuggestionKind", func() (any, error) {
		var err error
		kind, err = r.side.service.SuggestionKind(r.ctx, r.ids.artifact, target.id)
		return kind, err
	}); err != nil {
		return err
	}
	if err := r.operation("AcceptSuggestion", func() (any, error) {
		return nil, r.side.service.AcceptSuggestion(r.ctx, r.ids.artifact, target.id, suggestedWording, flowActor)
	}); err != nil {
		return err
	}
	accepted := true
	suggestion, err := json.Marshal(model.Suggestion{ReplaceWith: suggestedWording, Accepted: &accepted})
	if err != nil {
		return err
	}
	resolver, err := json.Marshal(flowActor)
	if err != nil {
		return err
	}
	if _, err := r.tx.Exec(r.ctx, `
		update comments set resolved = true, resolved_by = $2, resolved_at = $3, suggestion = $4
		where id = $1 and suggestion->>'accepted' is null
	`, target.id, resolver, flowAt, suggestion); err != nil {
		return err
	}
	record := target.record()
	record.Kind, record.Resolved, record.Status = kind, true, "accepted"
	if err := r.project(target.id, record, reusedRendering); err != nil {
		return err
	}
	return r.operation("NamedVersion", func() (any, error) {
		named, err := r.side.service.NamedVersion(r.ctx, r.ids.artifact, target.body, flowActor)
		return comparableVersion(named), err
	})
}

func comparableVersion(result VersionResult) VersionResult {
	result.Version.CreatedAt = time.Time{}
	result.Blocks = graphstore.Uncaused{}
	return result
}
