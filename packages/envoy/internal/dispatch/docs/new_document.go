package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ArtifactColumns = `id::text, issue_key, project_key, session_id, ref_key, slug, name, kind, is_primary, coalesce(role, ''), created_by, created_at, artifact_deletions.deleted_at, artifact_deletions.deleted_by, exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)`

const ArtifactDeletionJoin = ` left join artifact_deletions on artifact_deletions.artifact_id = artifacts.id`

func ScanArtifact(row pgx.Row, extra ...any) (model.Artifact, error) {
	var artifact model.Artifact
	var project *string
	var createdBy, deletedBy []byte
	targets := make([]any, 0, 15+len(extra))
	targets = append(targets,
		&artifact.ID, &artifact.IssueKey, &project, &artifact.SessionID, &artifact.RefKey, &artifact.Slug,
		&artifact.Name, &artifact.Kind, &artifact.Primary, &artifact.Role, &createdBy, &artifact.CreatedAt,
		&artifact.DeletedAt, &deletedBy, &artifact.Retired,
	)
	targets = append(targets, extra...)
	if err := row.Scan(targets...); err != nil {
		return model.Artifact{}, err
	}
	if project != nil {
		artifact.Project = *project
	}
	if err := json.Unmarshal(createdBy, &artifact.CreatedBy); err != nil {
		return model.Artifact{}, fmt.Errorf("decode artifact author: %w", err)
	}
	var err error
	if artifact.DeletedAt, artifact.DeletedBy, err = model.DeletedPostMark(artifact.DeletedAt, deletedBy); err != nil {
		return model.Artifact{}, fmt.Errorf("decode the actor that deleted the artifact: %w", err)
	}
	return artifact, nil
}

type NewArtifact struct {
	IssueKey  *string
	Project   *string
	Session   *string
	RefPrefix string
	Slug      string
	Name      string
	Kind      string
	Role      *string
	CreatedBy model.Actor
}

// LockProjectArtifacts serialises the creation of one project's own documents (not its issues')
// for the rest of tx, as api's lockAgentArtifacts does a conversation's. A project's upload
// otherwise locks no row before it looks its artifact up by name or slug and takes a new slug, so
// two uploads at once - `plan.md` and `plan-md` - could each miss the other and leave two
// documents that one reference names. The API also takes this lock before rereading the row for
// a title correction or removal of a project document (beginArtifactWrite). These writes take
// the project lock before any row lock, room lock or document owner lock. The wait lifts the
// session's default statement_timeout while keeping any bound the transaction set of its own
// (store.ExecLockWait), since another upload holds the lock through its write.
func LockProjectArtifacts(ctx context.Context, tx pgx.Tx, project string) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('project-artifacts:' || $1))`, project); err != nil {
		return fmt.Errorf("lock the project's documents: %w", err)
	}
	return nil
}

func QueueNewArtifact(ctx context.Context, ledger *Ledger, row NewArtifact) (model.Artifact, graphstore.Uncaused, error) {
	if ledger == nil || ledger.tx == nil {
		return model.Artifact{}, graphstore.Uncaused{}, errUnjoined
	}
	createdBy, err := json.Marshal(row.CreatedBy)
	if err != nil {
		return model.Artifact{}, graphstore.Uncaused{}, fmt.Errorf("encode JSON: %w", err)
	}
	artifact := model.Artifact{
		IssueKey: row.IssueKey, Project: stringOf(row.Project), SessionID: row.Session,
		RefKey: row.RefPrefix + "/" + row.Slug, Slug: row.Slug, Name: row.Name, Kind: row.Kind, Role: stringOf(row.Role),
	}
	if err := json.Unmarshal(createdBy, &artifact.CreatedBy); err != nil {
		return model.Artifact{}, graphstore.Uncaused{}, fmt.Errorf("decode artifact author: %w", err)
	}
	if err := ledger.tx.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&artifact.ID); err != nil {
		return model.Artifact{}, graphstore.Uncaused{}, err
	}
	if artifact.CreatedAt, err = graphstore.StatementTime(ctx, ledger.tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
		return model.Artifact{}, graphstore.Uncaused{}, err
	}
	var documentNode graphstore.Uncaused
	if graphstore.AddressFits(artifact.RefKey) {
		node := graphstore.Created(graphstore.ArtifactNode(artifact.RefKey, artifact.Project, stringOf(row.Session), row.CreatedBy, artifact.CreatedAt))
		held, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, ledger.tx, graphstore.KindArtifact, artifact.RefKey)
		if err != nil {
			return model.Artifact{}, graphstore.Uncaused{}, err
		}
		var stated []graphstore.Tuple
		if found && held.State != graphstore.StateGone {
			node.Restates = false
			for _, state := range []string{graphstore.StateGone, graphstore.StateLive} {
				stated = append(stated, graphstore.Tuple{
					FromKind: graphstore.KindArtifact, FromID: artifact.RefKey,
					Kind: graphstore.AttributeState, ToKind: graphstore.KindValue, ToID: state,
					At: artifact.CreatedAt, Who: row.CreatedBy, Asserted: true,
				})
			}
		}
		documentNode = graphstore.PlanUncaused([]graphstore.Node{node}, stated)
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, documentNode)
			return nil
		}); err != nil {
			return model.Artifact{}, graphstore.Uncaused{}, err
		}
	}
	ledger.RegisterPendingArtifact(artifact.ID, refs.DocumentAddress{
		RefKey: artifact.RefKey, IssueKey: stringOf(row.IssueKey), Ref: refs.ArtifactRef(artifact.IssueKey, artifact.Project, artifact.SessionID, artifact.Slug, artifact.Kind, artifact.Primary),
		Project: artifact.Project, Session: stringOf(row.Session),
	})
	return artifact, documentNode, ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", `
			insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, is_primary, role, created_by, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, false, $8, $9, $10)
		`, artifact.ID, row.IssueKey, row.Project, row.Session, row.Slug, row.Name, row.Kind, row.Role, createdBy, artifact.CreatedAt)
		return nil
	})
}

func stringOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

type WrittenText struct {
	Markdown       string
	Version        model.Version
	ReadBack       *pmdoc.Node
	Changes        model.ReferenceChanges
	Blocks         graphstore.Uncaused
	Node           graphstore.Uncaused
	OwesSettlement bool
	Repaired       bool
}

func WriteDocumentText(ctx context.Context, documents API, artifactID, markdown string, actor model.Actor, summary *string, created bool, precondition *model.EditPrecondition) (WrittenText, error) {
	ledger := ledgerFrom(ctx)
	tx, joined := txFromContext(ctx)
	if !joined {
		return WrittenText{}, errUnjoined
	}
	var stored Stored
	var err error
	if created {
		stored, err = documents.SeedText(ctx, artifactID, markdown, actor)
	} else {
		stored, err = documents.ReplaceText(ctx, artifactID, markdown, actor, precondition)
	}
	if err != nil {
		return WrittenText{}, err
	}
	version, err := ledger.QueueVersion(ctx, artifactID, stored.Markdown, []model.Actor{actor}, summary, ledger.SchemaVersionOf(artifactID, stored.Markdown))
	if err != nil {
		return WrittenText{}, err
	}
	ledger.WroteVersion(artifactID, version)
	if err := RecordTaskProgress(ctx, tx, artifactID, stored.Tree); err != nil {
		return WrittenText{}, err
	}
	changes, blocks, err := documents.IndexDocumentReferences(ctx, artifactID, version.Number, stored.Markdown)
	if err != nil {
		return WrittenText{}, err
	}
	owes := !created || ledger.seedOwes(artifactID)
	return WrittenText{
		Markdown: stored.Markdown, Version: version, ReadBack: ledger.ReadBackOf(artifactID, stored.Markdown),
		Changes: changes, Blocks: blocks, OwesSettlement: owes,
		Repaired: ledger.repairedOf(artifactID, stored.Markdown),
	}, nil
}

func CreateDocument(ctx context.Context, documents API, row NewArtifact, markdown string) (model.Artifact, WrittenText, error) {
	ledger := ledgerFrom(ctx)
	if _, joined := txFromContext(ctx); !joined {
		return model.Artifact{}, WrittenText{}, errUnjoined
	}
	row.Kind = "doc"
	artifact, node, err := QueueNewArtifact(ctx, ledger, row)
	if err != nil {
		return model.Artifact{}, WrittenText{}, err
	}
	written, err := WriteDocumentText(withVersionedSeed(ctx), documents, artifact.ID, markdown, row.CreatedBy, nil, true, nil)
	if err != nil {
		return model.Artifact{}, WrittenText{}, err
	}
	artifact.Versions = []model.Version{written.Version}
	written.Node = node
	return artifact, written, nil
}

type versionedSeedContextKey struct{}

func withVersionedSeed(ctx context.Context) context.Context {
	return context.WithValue(ctx, versionedSeedContextKey{}, true)
}

func isVersionedSeed(ctx context.Context) bool {
	versioned, _ := ctx.Value(versionedSeedContextKey{}).(bool)
	return versioned
}

func seedOwesSettlement(tree *pmdoc.Node) bool {
	return pmdoc.BlockIDRepairCount(tree) > 0 || pmdoc.HoldsAskBlock(tree) ||
		slices.ContainsFunc(checkBlockNodes(tree), func(node *pmdoc.Node) bool {
			return CarriesCICheck(CheckAttributesOf(node))
		})
}

func ArtifactCreatedEventPayload(artifact model.Artifact, changes model.ReferenceChanges) map[string]any {
	payload := map[string]any{"artifact": artifact}
	model.NameReferenceChanges(payload, changes)
	return payload
}
