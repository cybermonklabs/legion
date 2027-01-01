package docs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type API interface {
	hookAPI
	SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (Stored, error)
	ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (Stored, error)
	IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error)
	RebuildDocument(ctx context.Context, artifactID string, markdown *string, actor model.Actor, precondition *model.EditPrecondition) (RebuildReport, VersionResult, error)
	Text(ctx context.Context, artifactID string) (string, error)
	ChangedSinceVersion(ctx context.Context, artifactID, markdown string) (bool, error)
	TextWithToken(ctx context.Context, artifactID string) (string, string, error)
	UploadRefusal(ctx context.Context, artifactID string, sender model.Actor, precondition *model.EditPrecondition) error
	TextWithSchemaVersion(ctx context.Context, artifactID string) (versions.Stored, error)
	Blocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error)
	TextWithBlocks(ctx context.Context, artifactID string) (string, []model.ArtifactBlock, error)
	TextWithTokenAndBlocks(ctx context.Context, artifactID string) (string, string, []model.ArtifactBlock, error)
	BlockPath(ctx context.Context, artifactID, blockID string) (model.BlockPath, error)
	SnapshotVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error)
	SettleVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error)
	SetFormGate(gate FormGate)
	SettleIssueDocuments(ctx context.Context, issueKey string) error
	PrepareIssueClose(ctx context.Context, issueKey string, deferred []CloseSnapshot) error
	WriteIssueAskStates(ctx context.Context, issueKey string, asks []asks.Ask, actor model.Actor, stripUnindexed bool) error
	MarkReopenOwedAskDocuments(ctx context.Context, issueKey string, reopened []string) error
	ClosedIssueVersions(ctx context.Context, issueKey string) ([]ClosedIssueVersion, error)
	FollowClosedIssueVersions(ctx context.Context, issueKey string, versions []ClosedIssueVersion) error
	LoadBeforeLock(ctx context.Context, artifactID string, owner store.Owner) (context.Context, store.TurnLoad)
	StoredHistoryBytes(ctx context.Context, pool *store.Pool, artifactID string) (int64, error)
	ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error)
	PreviewEdit(ctx context.Context, artifactID string, ops []model.EditOp, base model.EditPrecondition) (before, after, token string, err error)
	PreviewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error)
	// kept for one release: stored-ask-state
	KeepAskBlockInStep(ctx context.Context, ask asks.Ask, actor model.Actor) error
	SetAskBlockText(ctx context.Context, artifactID, blockID string, edit AskBlockEdit, actor model.Actor, precondition *model.EditPrecondition) (AskBlockText, error)
	TextWithAsks(ctx context.Context, artifactID string, withBlocks bool) (AskedText, error)
	TextsWithAsks(ctx context.Context, artifactIDs []string, withBlocks bool) ([]AskedText, error)
	// kept for one release: heading-keep
	DecisionHeading(ctx context.Context, q store.Queryer, artifactID, blockID string) (HeadingDecision, bool, error)
	// kept for one release: stored-ask-state
	KeptText(ctx context.Context, artifactID string, withBlocks bool) (AskedText, error)
	// kept for one release: stored-ask-state
	KeptTexts(ctx context.Context, artifactIDs []string, withBlocks bool) ([]AskedText, error)
	VersionAskedText(ctx context.Context, artifactID string, stored versions.Stored, withBlocks, kept bool) (AskedText, error)
	ScheduleSettlement(artifactID string)
	SettleCopiesOf(ctx context.Context, ask asks.Ask) error
	MarkQuote(ctx context.Context, artifactID string, mark MarkSpec, quote string, occurrence *int) (Anchored, error)
	VerifyMark(ctx context.Context, artifactID string, kind MarkKind, id string) (Anchored, error)
	SuggestionKind(ctx context.Context, artifactID, id string) (string, error)
	AcceptSuggestion(ctx context.Context, artifactID, commentID, markID, replaceWith string, actor model.Actor) error
	RejectSuggestion(ctx context.Context, artifactID, commentID, markID string, actor model.Actor) error
	RejectDeletedCommentSuggestion(ctx context.Context, artifactID, commentID, markID string, actor model.Actor) (string, error)
	ProjectMark(ctx context.Context, artifactID, markID string, record MarkRecord, actor model.Actor) error
	Join(ctx context.Context, tx pgx.Tx) (context.Context, *Ledger)
	JoinMark(ctx context.Context, artifactID string, kind MarkKind, id string, verified Anchored) (Anchored, error)
	NamedVersion(ctx context.Context, artifactID, summary string, actor model.Actor) (VersionResult, error)
	Evict(ctx context.Context, artifactID string) error
	PublishRoomSignals(sent RoomSignals)
	CloseDeletedRoom(ctx context.Context, artifactID string) error
}

// Stored is the text that SeedText or ReplaceText wrote. Under RequiringToken, Token is the token of the
// document as the write leaves it, the marks on its text included, and Pending are the authors of the
// edits that the write read and no version names yet.
type Stored struct {
	Markdown string
	Tree     *pmdoc.Node
	Token    string
	Pending  []model.Actor
}

type VersionResult struct {
	Version model.Version
	Wrote   bool
	Changes model.ReferenceChanges
	Blocks  graphstore.Uncaused
	held    renderedTree // kept for one release: decisions-step
}

type EditOutcome struct {
	Applied         int
	Changed         bool
	Unchanged       []int
	Token           string
	AddedAskBlocks  []AddedAskBlock
	Written         string
	UnguardedBlocks []model.EditBlockPrecondition
	reworded        []askBlock
}

// RewordsAsks is whether the edit changed what a block that already stood asks.
func (e EditOutcome) RewordsAsks() bool { return len(e.reworded) > 0 }

// RewordedAnsweredAsks reads the answered asks whose blocks the edit changed and left asking something
// else than what was answered.
func (e EditOutcome) RewordedAnsweredAsks(ctx context.Context, q store.Queryer, artifactID string) ([]asks.Ask, error) {
	blocks := make([]string, len(e.reworded))
	for index, block := range e.reworded {
		blocks[index] = block.id
	}
	held, err := asks.InBlocksUnchecked(ctx, q, artifactID, blocks)
	if err != nil {
		return nil, err
	}
	var reworded []asks.Ask
	for _, block := range e.reworded {
		if ask, asked := held[block.id]; asked && ask.State == "answered" && !block.asks(ask.Previous()) {
			reworded = append(reworded, ask)
		}
	}
	return reworded, nil
}

type AddedAskBlock struct {
	ID       string
	Question string
}
