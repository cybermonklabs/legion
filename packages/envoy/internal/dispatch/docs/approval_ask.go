package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const ApprovalDocumentsJSONPath = `jsonb_path_query_array(a.approval, '$.documents[*].artifact_id')`

func OpenApprovalAsk(ctx context.Context, tx pgx.Tx, artifactID string) (*model.Ask, error) {
	return OpenApprovalAskForDocuments(ctx, tx, []string{artifactID})
}

func OpenApprovalAskForDocuments(ctx context.Context, q store.Queryer, artifactIDs []string) (*model.Ask, error) {
	return openApprovalAskAmong(ctx, q, artifactIDs, nil)
}

// LockApprovalVersion holds the room's write lock until transaction end and checks that version
// is the latest settled version with no later stored content changes.
func LockApprovalVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int) (bool, error) {
	if err := LockDocumentRoom(ctx, tx, artifactID); err != nil {
		return false, err
	}
	var current int
	var cursor int64
	err := tx.QueryRow(ctx, `
		select number, doc_update_version from artifact_versions
		where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&current, &cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the current approval version: %w", err)
	}
	if current != version {
		return false, nil
	}
	changed, err := contentChangedSinceVersion(ctx, tx, artifactID, cursor)
	return !changed, err
}

func openApprovalAskAmong(ctx context.Context, q store.Queryer, artifactIDs, restored []string) (*model.Ask, error) {
	state := `a.state = 'open'`
	args := []any{artifactIDs}
	if len(restored) > 0 {
		state = `(a.state = 'open' or a.id = any($2::uuid[]))`
		args = append(args, restored)
	}
	row := q.QueryRow(ctx, `
		select `+AskColumns+`
		from asks a
		where a.kind = 'approval' and `+state+` and `+ApprovalDocumentsJSONPath+` ?| $1::text[]
		order by a.created_at desc, a.id desc
		limit 1
	`, args...)
	ask, err := ScanAsk(row)
	if err == nil {
		if ask.State != "open" {
			ask.State, ask.Answer, ask.Resolution = "open", nil, nil
		}
		return &ask, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return nil, fmt.Errorf("read open approval ask: %w", err)
}

func openApprovalAsk(ctx context.Context, tx pgx.Tx, artifactID string) (*model.Ask, error) {
	unsent := unsentAsks(ctx, tx)
	if ask := unsent.Approval(artifactID); ask != nil {
		if ask.State != "open" {
			return nil, nil
		}
		return ask, nil
	}
	return openApprovalAskAmong(ctx, tx, []string{artifactID}, unsent.Restored())
}

func MoveApprovalAsk(ctx context.Context, tx pgx.Tx, broker *events.Broker, artifactID string, version model.Version, markdown string, mover model.Actor, bySettlement bool, origins text.Origins) error {
	return moveApprovalAsk(ctx, tx, broker, artifactID, version, versions.Stored{Text: markdown}, nil, mover, nil, bySettlement, origins)
}

func moveApprovalAsk(ctx context.Context, tx pgx.Tx, broker *events.Broker, artifactID string, version model.Version, stored versions.Stored, tree *pmdoc.Node, mover model.Actor, keptEditor *model.Actor, bySettlement bool, origins text.Origins) error {
	ask, err := openApprovalAsk(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	if ask == nil {
		return nil
	}
	moved := ask.Approval.Document(artifactID)
	if moved == nil || moved.Version == version.Number {
		return nil
	}
	if keptEditor != nil && moved.Version < version.Number-1 {
		mover = *keptEditor
	}
	summary, err := ApprovalAskSummary(*ask)
	if err != nil {
		return err
	}
	keepsTurn := false
	if bySettlement && moved.RequestedVersion == moved.Version {
		if keepsTurn, err = restoresApprovedText(ctx, tx, artifactID, moved.Version, stored.Text); err != nil {
			return err
		}
		if !keepsTurn {
			if keepsTurn, err = changesAskAttributesAlone(ctx, tx, artifactID, moved.Version, version.Number, stored, tree); err != nil {
				return err
			}
		}
	}
	documents := slices.Clone(ask.Approval.Documents)
	for index := range documents {
		if documents[index].ArtifactID == artifactID {
			documents[index].Version = version.Number
			if keepsTurn {
				documents[index].RequestedVersion = version.Number
			}
		}
	}
	quiet := keepsTurn || ApprovalAwaitsHandBack(ask.Approval.Documents)
	if err := rewriteApprovalAsk(ctx, tx, broker, ask, mover, documents, summary, origins, quiet); err != nil {
		return err
	}
	unsentAsks(ctx, tx).KeepApproval(artifactID, ask)
	return nil
}

func RewriteApprovalAsk(
	ctx context.Context,
	tx pgx.Tx,
	broker *events.Broker,
	ask *model.Ask,
	actor model.Actor,
	documents []model.AskApprovalDocument,
	summary string,
	origins text.Origins,
) error {
	quiet := approvalMoves(ask.Approval.Documents, documents) && ApprovalAwaitsHandBack(ask.Approval.Documents)
	return rewriteApprovalAsk(ctx, tx, broker, ask, actor, documents, summary, origins, quiet)
}

func rewriteApprovalAsk(
	ctx context.Context,
	tx pgx.Tx,
	broker *events.Broker,
	ask *model.Ask,
	actor model.Actor,
	documents []model.AskApprovalDocument,
	summary string,
	origins text.Origins,
	quiet bool,
) error {
	if ledgerFrom(ctx) == nil {
		return errUnjoined
	}
	sink := eventSink(ctx)
	previous := model.NewAskEditPrevious(*ask)
	ask.Question = ApprovalQuestion(documents, summary)
	reworded := *ask.Approval
	reworded.Documents = documents
	ask.Approval = &reworded
	approval, err := EncodeApproval(ask.Approval)
	if err != nil {
		return err
	}
	reader := refs.NewReader(ctx, tx, ask.Author, "ask", ask.ID, origins)
	// A request is on no block, so no document block holds it and its own refs rows index its
	// whole question (refs.AskIndexedText).
	indexed := refs.AskIndexedText(*ask, false)
	changes, index, err := planEditedAskReferences(ctx, tx, reader, *ask, indexed, previous.Question)
	if err != nil {
		return fmt.Errorf("index approval ask: %w", err)
	}
	var editedAt time.Time
	var issueSpec *string
	if err := tx.QueryRow(ctx, `select clock_timestamp(), `+refs.IssueSpec(`$1::text`), ask.IssueKey).Scan(&editedAt, &issueSpec); err != nil {
		return fmt.Errorf("read approval ask edit time: %w", err)
	}
	ask.EditedAt = askTimestamp(&editedAt)
	row := *ask
	changes, parts, err := planAskPartsCounted(ctx, tx, reader, row, refs.AskIndexedText(row, false), editedAt, true, changes)
	if err != nil {
		return fmt.Errorf("index the parts of approval ask %s: %w", ask.ID, err)
	}
	payload := model.NewAskEditEventPayload(row, previous, actor, changes, refs.AskScopeOf(row, stringOf(issueSpec)))
	payload.Quiet = quiet
	return write(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("rewrite approval ask", `
			update asks
			set question = $2, approval = $3, edited_at = $4
			where id = $1
		`, ask.ID, row.Question, approval, editedAt)
		if err := index(b); err != nil {
			return fmt.Errorf("index approval ask: %w", err)
		}
		if err := parts(b); err != nil {
			return fmt.Errorf("index the parts of approval ask %s: %w", ask.ID, err)
		}
		if err := broker.QueueAppend(b, model.Event{
			IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID,
			Type: "ask.edited", Actor: actor, Payload: payload,
		}, sink); err != nil {
			return fmt.Errorf("append approval ask edit: %w", err)
		}
		refs.QueueStamp(b, "ask", ask.ID)
		return nil
	})
}

func EncodeApproval(approval *model.AskApproval) ([]byte, error) {
	encoded, err := json.Marshal(approval)
	if err != nil {
		return nil, fmt.Errorf("encode approval ask: %w", err)
	}
	return encoded, nil
}

func ApprovalQuestion(documents []model.AskApprovalDocument, summary string) string {
	named := make([]string, 0, len(documents))
	for _, document := range documents {
		named = append(named, fmt.Sprintf("%s (version %d)", document.Name, document.Version))
	}
	question := "Approve " + joinWithAnd(named) + "?"
	if summary == "" {
		return question
	}
	return question + " " + summary
}

func joinWithAnd(parts []string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

func ApprovalAskSummary(ask model.Ask) (string, error) {
	candidates := [][]model.AskApprovalDocument{ask.Approval.Documents}
	if len(ask.Approval.Documents) > 1 {
		candidates = append(candidates, ask.Approval.Documents[:1])
	}
	for _, documents := range candidates {
		prefix := ApprovalQuestion(documents, "")
		if ask.Question == prefix {
			return "", nil
		}
		if summary, ok := strings.CutPrefix(ask.Question, prefix+" "); ok && summary != "" {
			return summary, nil
		}
	}
	return "", fmt.Errorf("approval ask %s has a question not written by the approval route", ask.ID)
}

func approvalMoves(current, next []model.AskApprovalDocument) bool {
	for _, document := range next {
		for _, before := range current {
			if before.ArtifactID == document.ArtifactID && before.Version != document.Version {
				return true
			}
		}
	}
	return false
}

func ApprovalAwaitsHandBack(documents []model.AskApprovalDocument) bool {
	for _, document := range documents {
		if document.RequestedVersion < document.Version {
			return true
		}
	}
	return false
}
