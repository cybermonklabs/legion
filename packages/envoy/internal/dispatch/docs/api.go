package docs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type API interface {
	SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (Stored, error)
	ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (Stored, error)
	IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error)
	RebuildDocument(ctx context.Context, artifactID string, markdown *string, actor model.Actor, precondition *model.EditPrecondition) (RebuildReport, VersionResult, error)
	InjectSchemaInvalidForTest(ctx context.Context, artifactID string) error
	InjectUnknownElementForTest(ctx context.Context, artifactID string) error
	InjectEmptiedTaskForTest(ctx context.Context, artifactID string) error
	SeedStoredVersionForTest(ctx context.Context, artifactID, markdown string, tree []byte, progress SeedTaskProgress) (model.Version, error)
	Text(ctx context.Context, artifactID string) (string, error)
	TextWithToken(ctx context.Context, artifactID string) (string, string, error)
	TextWithSchemaVersion(ctx context.Context, artifactID string) (versions.Stored, error)
	Blocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error)
	TextWithBlocks(ctx context.Context, artifactID string) (string, []model.ArtifactBlock, error)
	TextWithTokenAndBlocks(ctx context.Context, artifactID string) (string, string, []model.ArtifactBlock, error)
	BlockPath(ctx context.Context, artifactID, blockID string) (model.BlockPath, error)
	SnapshotVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error)
	SettleVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error)
	SetFormGate(gate FormGate)
	SettleIssueDocuments(ctx context.Context, issueKey string) error
	WriteIssueAskStates(ctx context.Context, issueKey string, asks []model.Ask, actor model.Actor, markUnindexed bool) ([]BlockRef, error)
	MarkReopenOwedAskDocuments(ctx context.Context, issueKey string) error
	ClosedIssueVersions(ctx context.Context, issueKey string) ([]ClosedIssueVersion, error)
	FollowClosedIssueVersions(ctx context.Context, issueKey string, versions []ClosedIssueVersion) error
	AcquireConditionalEdit(ctx context.Context, artifactID string) (func(), error)
	ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error)
	DocumentToken(ctx context.Context, artifactID string) (string, error)
	PreviewEdit(ctx context.Context, artifactID string, ops []model.EditOp, base model.EditPrecondition) (before, after, token string, err error)
	PreviewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error)
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	KeepAskBlockInStep(ctx context.Context, ask model.Ask, actor model.Actor) error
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
	SettleCopiesOf(ctx context.Context, ask model.Ask) error
	MarkQuote(ctx context.Context, artifactID string, mark MarkSpec, quote string, occurrence *int) (Anchored, error)
	VerifyMark(ctx context.Context, artifactID string, kind MarkKind, id string) (Anchored, error)
	BlockForQuote(ctx context.Context, artifactID, quote string) (string, error)
	SuggestionKind(ctx context.Context, artifactID, id string) (string, error)
	AcceptSuggestion(ctx context.Context, artifactID, id, replaceWith string, actor model.Actor) error
	RejectSuggestion(ctx context.Context, artifactID, id string, actor model.Actor) error
	RejectDeletedCommentSuggestion(ctx context.Context, artifactID, id string, actor model.Actor) (string, error)
	ProjectMark(ctx context.Context, artifactID, markID string, record MarkRecord, actor model.Actor) error
	Join(ctx context.Context, tx pgx.Tx) (context.Context, *Ledger)
	JoinWrite(ctx context.Context, artifactID string) error
	NamedVersion(ctx context.Context, artifactID, summary string, actor model.Actor) (VersionResult, error)
	Evict(ctx context.Context, artifactID string) error
	CloseDeletedRoom(ctx context.Context, artifactID string) error
	Quiesce(ctx context.Context) error
	SpellingTries(ctx context.Context, prelock func(ctx context.Context), try func(ctx context.Context)) error
	SpellUploadBeforeLock(ctx context.Context, artifactID, markdown string, created bool)
	SpellEditBeforeLock(ctx context.Context, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition)
	SpellCaptureBeforeLock(ctx context.Context, artifactID string)
	SpellSuggestionBeforeLock(ctx context.Context, artifactID, markID, replaceWith string, accept bool)
	SpellAskBlockBeforeLock(ctx context.Context, artifactID, blockID string, edit AskBlockEdit)
	SpellRebuildBeforeLock(ctx context.Context, artifactID string, markdown *string)
	SeedRendering(ctx context.Context, markdown string) (string, error)
	ReplacementRendering(ctx context.Context, markdown string) (string, error)
}

type Stored struct {
	Markdown string
	Tree     *pmdoc.Node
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
}

type AddedAskBlock struct {
	ID       string
	Question string
}
