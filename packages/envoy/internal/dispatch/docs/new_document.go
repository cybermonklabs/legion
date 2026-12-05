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

// The artifact upload handler (api's storeArtifact) and CreateDocument share the functions that
// insert an artifact row and write a markdown document's whole text. CreateDocument makes those
// writes without an upload request. The functions run in the read phase of a transaction joined
// with the document service (Join). They queue writes on the ledger, which Commit sends as one
// batch in the write phase.

// ArtifactColumns is the canonical artifact column list ScanArtifact reads, over the artifacts
// table unaliased. kind is the kind this build answers, tree for an issue's tree artifact
// (model.ArtifactKindSQL). role is read beside its node's query value
// (graphstore.ArtifactQueryRoleSQL), and ScanArtifact takes the row's own where it holds one
// (PlaceArtifact): model.Artifact carries it as "" when the document plays no role, and a document
// of an issue born converted carries none in its row but plays its node's query (R8 of the
// issue-tree spec keeps the read's role), the issue's decisions query among them
// (model.Artifact.DecisionsQuery). model.Artifact.Retired is whether artifact_retirements holds a
// row for the document, and last comes the room the document is edited in, its document_rooms
// row's room or its own id (model.Artifact.Room, refs.DocumentRoomSQL).
var ArtifactColumns = `id::text, issue_key, project_key, session_id, ref_key, slug, name, ` + model.ArtifactKindSQL("artifacts") + `, is_primary, role, ` +
	graphstore.ArtifactQueryRoleSQL + `, created_by, created_at, exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id), ` +
	`(` + refs.DocumentRoomSQL("artifacts.id") + `)::text`

// ScanArtifact reads ArtifactColumns; extra receives the columns a row carries after them. A
// session-owned artifact's project is "". It sets what the row's role columns and its room say
// past the columns themselves (PlaceArtifact).
func ScanArtifact(row pgx.Row, extra ...any) (model.Artifact, error) {
	var artifact model.Artifact
	var project, role, queryRole *string
	var createdBy []byte
	targets := make([]any, 0, 15+len(extra))
	targets = append(targets,
		&artifact.ID, &artifact.IssueKey, &project, &artifact.SessionID, &artifact.RefKey, &artifact.Slug,
		&artifact.Name, &artifact.Kind, &artifact.Primary, &role, &queryRole, &createdBy, &artifact.CreatedAt, &artifact.Retired,
		&artifact.Room,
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
	PlaceArtifact(&artifact, role, queryRole)
	return artifact, nil
}

// PlaceArtifact sets what an artifact row's role columns and its room (ArtifactColumns) say past
// the columns themselves: the role it plays, its row's own, else the query its node is of
// (graphstore.ArtifactQueryRoleSQL); whether it is its issue's decisions query - a document whose
// node is a query node of query `decisions` and which no document_rooms row joins to a room, as
// refs.DecisionsQuerySQL reads it; and the fragment of its room that holds it - its own id's in an
// issue room (an issue room's tree), the room's own fragment where the document is its own room,
// as fragmentOf names it, none for the decisions query. Every reader of an artifact row sets these
// here (ScanArtifact, api's loadArtifactsByRefKey), and a write that creates an artifact sets them
// on the row its insert will leave (QueueNewArtifact).
func PlaceArtifact(artifact *model.Artifact, role, queryRole *string) {
	artifact.Role = stringOf(queryRole)
	if role != nil {
		artifact.Role = *role
	}
	artifact.DecisionsQuery = artifact.Kind == "doc" && stringOf(queryRole) == graphstore.QueryDecisions && artifact.Room == artifact.ID
	switch {
	case artifact.DecisionsQuery:
	case artifact.Room != artifact.ID:
		artifact.Fragment = artifact.ID
	default:
		artifact.Fragment = model.ArtifactFragmentOwn
	}
}

// NewArtifact is the row a write that creates an artifact inserts: its owner (an issue with its
// project, a project alone, or an agent's conversation alone), what the owner's artifacts'
// ref_key holds before `/<slug>` (RefPrefix: the issue's key, the project's, or the
// conversation's owner key), the slug the write took for it within that owner, its name, its
// kind (doc, image or file), the role its slug gives it (nil for none) and who created it. The
// row is never primary: an issue's spec is created with the issue, by the issue's own write.
//
// Query is the query value of a role document of a converted issue, which joins the issue's room
// and writes no role (Role is nil): its node is a query node of that name, which the read projects
// as its role; "" for every other document. MIME, Size and SHA256 are the bytes of an image's or a
// file's first version, which its node states beside it (graphstore.ArtifactBytes); a document's
// are unset.
type NewArtifact struct {
	IssueKey  *string
	Project   *string
	Session   *string
	RefPrefix string
	Slug      string
	Name      string
	Kind      string
	Role      *string
	Query     string
	MIME      string
	Size      int64
	SHA256    string
	CreatedBy model.Actor
}

// LockProjectArtifacts serialises the creation of one project's own documents (not its issues')
// for the rest of tx, as api's lockAgentArtifacts does a conversation's. A project's upload
// otherwise locks no row before it looks its artifact up by name or slug and takes a new slug, so
// two uploads at once - `plan.md` and `plan-md` - could each miss the other and leave two
// documents that one reference names. The API also takes this lock before rereading the row for
// a title correction or removal of a project document (beginArtifactWrite). These writes take
// the project lock before any row lock, room lock or document owner lock.
func LockProjectArtifacts(ctx context.Context, tx pgx.Tx, project string) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('project-artifacts:' || $1))`, project); err != nil {
		return fmt.Errorf("lock the project's documents: %w", err)
	}
	return nil
}

// QueueNewArtifact queues, on ledger, the insert of row, an artifact the transaction creates, and
// returns the row as the insert will leave it and the node the store holds at its address, which
// the caller states under the event that records the creation (graphstore.QueueCaused). Its id,
// which the document's own writes name before the row is written, is taken here
// (gen_random_uuid, which assigns no transaction id), in the statement that reads its
// created_at; its ref_key is the one the 0071 trigger fills in, the owner's RefPrefix and the
// slug. The caller has taken the slug (no other artifact of the owner holds it) under the lock
// that serialises the owner's new artifacts, and row.Role is the part the new document plays,
// which its slug decided: the row the insert leaves carries it, so the reads this transaction
// makes of the artifact it just created see it as every later reader will. A new document is its
// own room until the caller joins it to its issue's (api's queueIssueRoomJoin), and the row
// returned is placed in it (PlaceArtifact), playing row.Query where its row carries no role.
//
// The create's one time is read here, in the read phase, under the owner lock the caller holds: its
// row's created_at and its node's statements are both dated with it (graphstore.StatementTime),
// past every statement about the address, so a read as of a time reads them in the order the
// store appends them. Which row the node's live statement names is read from its cause, the
// artifact.created the caller appends (graphcensus's ownLiveStatement), not from this time.
//
// The node is written in the project of the issue or the project that owns the document, or
// between the parties of the conversation that does, before the row that names it, and it is the
// node this create makes (graphstore.Created): a query node of row.Query where it names one. It
// states beside it the facts the row projects: its part_of the issue that owns it, and an image's
// or a file's bytes (R16 of the issue-tree spec); a project's document and a conversation's file
// hang under no issue. The row's artifact_nodes row, which the statement that inserts the row
// inserts, names the node. A ref_key past the store's address bound is no node of it
// (graphstore.AddressFits), as every writer of the store leaves such an address out, and the node
// returned is then the zero Uncaused and the row has no artifact_nodes row. No row stands at the
// address, since the slug is free under the owner lock the caller holds, so a node there that is
// not gone stands behind no row: a document a build before this one removed, stating nothing,
// live or at a state a later release marked it with. The write states it gone and then live, both
// under the caller's event, so the new document's node carries no statement of the removed one's
// as its own; it states the two itself, so the node write states no state of its own beside them.
// Such a node is not restated (graphstore.Node's Restates), which would keep the state a later
// release marked the removed document's node with: its row moves to live with the statements, as
// the backfill writes a node another row left standing (graphcensus's writeObjectBatch). A caller
// whose owner records no event (an agent's conversation) leaves the node at the sentinel
// (graphstore.NoEvent).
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
		RefKey: row.RefPrefix + "/" + row.Slug, Slug: row.Slug, Name: row.Name, Kind: row.Kind,
	}
	if err := json.Unmarshal(createdBy, &artifact.CreatedBy); err != nil {
		return model.Artifact{}, graphstore.Uncaused{}, fmt.Errorf("decode artifact author: %w", err)
	}
	if err := ledger.tx.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&artifact.ID); err != nil {
		return model.Artifact{}, graphstore.Uncaused{}, err
	}
	artifact.Room = artifact.ID
	var queryRole *string
	if row.Query != "" {
		queryRole = &row.Query
	}
	PlaceArtifact(&artifact, row.Role, queryRole)
	if artifact.CreatedAt, err = graphstore.StatementTime(ctx, ledger.tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
		return model.Artifact{}, graphstore.Uncaused{}, err
	}
	var documentNode graphstore.Uncaused
	var nodeKind, nodeAddress *string
	if graphstore.AddressFits(artifact.RefKey) {
		at := artifact.CreatedAt
		var facts []graphstore.Tuple
		if row.IssueKey != nil {
			facts = append(facts, graphstore.ArtifactPartOf(artifact.RefKey, *row.IssueKey, row.CreatedBy, at))
		}
		if row.Kind != "doc" {
			facts = graphstore.ArtifactBytes(facts, artifact.RefKey, row.MIME, row.Size, row.SHA256, row.CreatedBy, at)
		}
		node := graphstore.Created(graphstore.ArtifactNode(artifact.RefKey, artifact.Project, stringOf(row.Session), row.CreatedBy, at))
		if row.Query != "" {
			node = graphstore.Created(graphstore.QueryNode(artifact.RefKey, artifact.Project, row.Query, row.CreatedBy, at))
			facts = graphstore.AttributeFacts(facts, node)
		}
		held, found, err := graphstore.ReadNode(ctx, ledger.tx, graphstore.KindArtifact, artifact.RefKey)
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
					At: at, Who: row.CreatedBy, Asserted: true,
				})
			}
		}
		documentNode = graphstore.PlanUncaused([]graphstore.Node{node}, append(stated, facts...))
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, documentNode)
			return nil
		}); err != nil {
			return model.Artifact{}, graphstore.Uncaused{}, err
		}
		storeKind := graphstore.KindArtifact
		nodeKind, nodeAddress = &storeKind, &artifact.RefKey
	}
	// The document work that follows runs before the insert below, so the address that insert
	// gives the row - its key, the issue holding it, none for a project's or a session's
	// document, its project or session, its own dispatch:// address, and the band its blocks rank
	// in - is recorded for the reads of this transaction that need it, with whether its node is a
	// query node: a block pointer of a new document is held to the document's key and its issue
	// (addressOfDocument), the nodes of its blocks carry its project or its session's party, text
	// this transaction indexes that cites the new document resolves to that row (refs.Pending),
	// and a version of it is a query version where its node is a query node (ReadVersionOwner). The
	// issue already has its row, so the address names no pending parent (refs.DocumentAddress).
	ledger.RegisterPendingArtifact(artifact.ID, refs.DocumentAddress{
		RefKey: artifact.RefKey, IssueKey: stringOf(row.IssueKey), Ref: refs.ArtifactRef(artifact.IssueKey, artifact.Project, artifact.SessionID, artifact.Slug, artifact.Kind, artifact.Primary),
		Project: artifact.Project, Session: stringOf(row.Session),
		Band: refs.DocumentBand(row.IssueKey, row.Kind, false, row.Role, row.Slug),
	}, row.Query)
	return artifact, documentNode, ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", `
			with artifact as (
				insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, is_primary, role, created_by, created_at)
				values ($1, $2, $3, $4, $5, $6, $7, false, $8, $9, $10)
				returning id
			)
			insert into artifact_nodes (artifact_id, node_kind, node_address)
			select id, $11, $12 from artifact where $11::text is not null
		`, artifact.ID, row.IssueKey, row.Project, row.Session, row.Slug, row.Name, row.Kind, row.Role, createdBy, artifact.CreatedAt, nodeKind, nodeAddress)
		return nil
	})
}

// QueueConvertedDocument queues, on ledger, what makes artifact its issue's document of a role
// (model.RoleDocumentSlugs) where its upload finds it at that role's slug playing none (api's
// storeArtifact): the conversion of a file or an image there into that document, which an upload
// of Markdown under its name makes (R15 of dispatch://INFRA-4071), or, on a converted issue, the
// repair of a document there that a release before this one left with no role. It queues the
// update of a file's or an image's row to kind doc, holding role where role is not nil, and records
// the address the row leaves for the reads this transaction makes before its write phase, which
// would read the stored row as it was (RegisterPendingArtifact): the room its version is indexed
// in, the band its blocks rank and hang in, and whether its versions are query versions.
//
// query is "" on an issue that has not converted, where the row takes role in its column. On a
// converted issue it is the role's query and role is nil: a converted issue's rows hold no role
// (R16 of dispatch://INFRA-1253), and the document is that query's node, as an upload of a new
// document of the role's name makes it (QueueNewArtifact's row.Query). Its node is written a
// query node (graphstore.QueryNode) with its part_of the issue, and its artifacts row is named on
// artifact_nodes where nothing names it yet. A file's or an image's node states the bytes of its
// newest version as values (graphstore.ArtifactBytes), which a document's node holds none of, so
// each it holds now (artifactBytesStatement) is retracted beside, on either kind of issue: the
// artifact census reads a document's row against a node with none. Both are dated at the store's
// time for the address (graphstore.StatementTime), read under the issue's owner lock the caller
// holds, and returned for the caller's event (graphstore.QueueCaused). A ref_key past the store's
// address bound is no node of it (graphstore.AddressFits), and nothing is written of it. The
// caller joins a converted file to the issue's room (api's queueIssueRoomJoin), as it joins a new
// document; a document a release before left keeps the room its text is edited in.
func QueueConvertedDocument(ctx context.Context, ledger *Ledger, artifact model.Artifact, role *string, query string, who model.Actor) (graphstore.Uncaused, error) {
	if ledger == nil || ledger.tx == nil {
		return graphstore.Uncaused{}, errUnjoined
	}
	file := artifact.Kind != "doc"
	if file {
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			b.Queue("", `update artifacts set kind = 'doc', role = $2 where id = $1 and kind <> 'doc'`, artifact.ID, role)
			return nil
		}); err != nil {
			return graphstore.Uncaused{}, err
		}
	}
	var documentNode graphstore.Uncaused
	if graphstore.AddressFits(artifact.RefKey) {
		var held [][2]string
		if file {
			rows, err := ledger.tx.Query(ctx, artifactBytesStatement, graphstore.KindArtifact, artifact.RefKey, artifactBytesAttributes)
			if err != nil {
				return graphstore.Uncaused{}, fmt.Errorf("read the bytes the node of %s states: %w", artifact.RefKey, err)
			}
			if held, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
				var value [2]string
				err := row.Scan(&value[0], &value[1])
				return value, err
			}); err != nil {
				return graphstore.Uncaused{}, fmt.Errorf("read the bytes the node of %s states: %w", artifact.RefKey, err)
			}
		}
		writesNode := query != "" && artifact.IssueKey != nil
		if writesNode || len(held) > 0 {
			at, err := graphstore.StatementTime(ctx, ledger.tx, graphstore.KindArtifact, artifact.RefKey)
			if err != nil {
				return graphstore.Uncaused{}, err
			}
			tuples := make([]graphstore.Tuple, 0, len(held)+1)
			for _, value := range held {
				tuples = append(tuples, graphstore.Tuple{
					FromKind: graphstore.KindArtifact, FromID: artifact.RefKey, Kind: value[0],
					ToKind: graphstore.KindValue, ToID: value[1],
					At: at, Who: who, SourceEvent: graphstore.NoEvent, Asserted: false,
				})
			}
			var nodes []graphstore.Node
			if writesNode {
				node := graphstore.QueryNode(artifact.RefKey, artifact.Project, query, who, at)
				node.Changed = true
				nodes = []graphstore.Node{node}
				tuples = graphstore.AttributeFacts(append(tuples, graphstore.ArtifactPartOf(artifact.RefKey, *artifact.IssueKey, who, at)), node)
			}
			documentNode = graphstore.PlanUncaused(nodes, tuples)
			if writesNode {
				if err := ledger.Queue(func(b *store.WriteBatch) error {
					graphstore.QueueNodes(b, documentNode)
					b.Queue("", `
						insert into artifact_nodes (artifact_id, node_kind, node_address) values ($1, $2, $3)
						on conflict (artifact_id) do nothing
					`, artifact.ID, graphstore.KindArtifact, artifact.RefKey)
					return nil
				}); err != nil {
					return graphstore.Uncaused{}, err
				}
			}
		}
	}
	ledger.RegisterPendingArtifact(artifact.ID, refs.DocumentAddress{
		RefKey: artifact.RefKey, IssueKey: stringOf(artifact.IssueKey),
		Ref:     refs.ArtifactRef(artifact.IssueKey, artifact.Project, artifact.SessionID, artifact.Slug, "doc", artifact.Primary),
		Project: artifact.Project, Session: stringOf(artifact.SessionID),
		Band: refs.DocumentBand(artifact.IssueKey, "doc", artifact.Primary, role, artifact.Slug),
	}, query)
	return documentNode, nil
}

// artifactBytesAttributes are the values the node of an image or a file states of its bytes
// (graphstore.ArtifactBytes), which a document's node states none of.
var artifactBytesAttributes = []string{graphstore.AttributeMIME, graphstore.AttributeSize, graphstore.AttributeSHA256}

// artifactBytesStatement reads, of the node $1/$2, each value of the attributes $3 it holds now:
// the newest tuple under each name, while that tuple asserts (graphstore.CurrentValue, read for
// all of them in one statement), as the attribute's name and its value.
var artifactBytesStatement = `select kind, to_id from (` + graphstore.CurrentTupleRead(`t.kind`, `t.kind, t.to_id, t.asserted`,
	`t.from_kind = $1 and t.from_id = $2 and t.kind = any($3::text[]) and t.to_kind = '`+graphstore.KindValue+`'`) + `) held
	where asserted`

func stringOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// WrittenText is what WriteDocumentText wrote: the document's markdown as the store renders it,
// the version that holds it as its insert will leave it, that rendering read back by its own parse
// (Ledger.ReadBackOf, nil when the write left none), what the version moves in the reference
// graph, and what its block index stated in the node and tuple store (Blocks). The index runs
// before the event that records the version exists, and no tuple may be updated afterwards, so
// the caller appends Blocks under that event, in the same transaction (graphstore.QueueCaused),
// as every other writer of a version does (VersionResult.Blocks).
//
// Node is what CreateDocument wrote of the new document's node (QueueNewArtifact) and of its first
// version's (WriteVersionNode), which its caller appends under the same event as Blocks
// (graphstore.QueueCaused): the document's creation. WriteDocumentText leaves it zero, since the
// document it writes has its node already and its caller writes the version's (api's
// storeArtifact).
//
// OwesSettlement is whether the write left the document owing a settlement, which its caller
// schedules once the transaction has committed (Service.ScheduleSettlement). Every write does but
// the seed of a document CreateDocument creates whose tree a settlement has nothing to write into
// (seedOwesSettlement), which records nothing owed (SeedText).
type WrittenText struct {
	Markdown       string
	Version        model.Version
	ReadBack       *pmdoc.Node
	Changes        model.ReferenceChanges
	Blocks         graphstore.Uncaused
	Node           graphstore.Uncaused
	OwesSettlement bool
}

// WriteDocumentText writes markdown as the whole text of the document artifactID and queues it as
// the document's next version (Ledger.QueueVersion, which numbers it), crediting actor alone,
// with summary naming the version (nil for an unnamed one). created says the transaction created
// the document, which holds no text yet, so its text is seeded (SeedText); otherwise the text
// replaces the document's (ReplaceText), which holds the replacement to precondition, the token
// of the version the caller believes it replaces: nil for a new document, and for a replacement
// that names no token, which ReplaceText takes unchecked (the upload route counts those,
// INFRA-4980). It then records the version over the write (Ledger.WroteVersion), which clears the
// credit of every edit the write read when it changed the document, queues the count of the
// document's task items after the version's insert, so the count names that version (LEGION-542),
// and indexes the version's references. ctx is the context Join returned: every read runs in the
// transaction it joined, and every write is queued on its ledger. It answers whether the write
// left the document owing a settlement (WrittenText.OwesSettlement): a replacement does, and so
// does a seed, unless CreateDocument made it and its tree needs no settlement (SeedText).
//
// It appends no event, so it states none of Blocks: the caller appends them under the event
// that records the write (graphstore.QueueCaused). An upload appends its event after any
// approval moves the replacement makes.
func WriteDocumentText(ctx context.Context, documents API, artifactID, markdown string, actor model.Actor, summary *string, created bool, precondition *model.EditPrecondition) (WrittenText, error) {
	ledger := ledgerFrom(ctx)
	tx, joined := txFromContext(ctx)
	if !joined {
		return WrittenText{}, errUnjoined
	}
	var stored string
	var err error
	if created {
		stored, err = documents.SeedText(ctx, artifactID, markdown, actor)
	} else {
		stored, err = documents.ReplaceText(ctx, artifactID, markdown, actor, precondition)
	}
	if err != nil {
		return WrittenText{}, err
	}
	version, err := ledger.QueueVersion(ctx, artifactID, stored, []model.Actor{actor}, summary)
	if err != nil {
		return WrittenText{}, err
	}
	// The version credits the writer alone, and holds the write to the document, which clears the
	// credit of every edit that write read when it changed the document. It carries the markdown
	// it stored, whose display tree the commit stores (Ledger.storeVersionTrees), since this write
	// queues the row itself.
	ledger.WroteVersion(artifactID, version, stored)
	readBack := ledger.ReadBackOf(artifactID, stored)
	if err := RecordWrittenTaskProgress(ctx, tx, artifactID, readBack, stored); err != nil {
		return WrittenText{}, err
	}
	changes, blocks, err := documents.IndexDocumentReferences(ctx, artifactID, version.Number, stored)
	if err != nil {
		return WrittenText{}, err
	}
	owes := !created || ledger.seedOwes(artifactID)
	return WrittenText{Markdown: stored, Version: version, ReadBack: readBack, Changes: changes, Blocks: blocks, OwesSettlement: owes}, nil
}

// CreateDocument creates a markdown document with no request behind it: it queues row's insert
// (whose Kind it sets to doc) and writes markdown as the document's first version, as an upload
// of a new document does (QueueNewArtifact, then WriteDocumentText). ctx is the context Join
// returned, and the caller queues the document's `artifact.created` event
// (ArtifactCreatedEventPayload) after them, appends under it what the document's node write and
// its block index stated (WrittenText.Node and Blocks, graphstore.QueueCaused), commits through
// the ledger and then schedules the document's settlement where the answer says the document
// owes one (WrittenText.OwesSettlement).
//
// The document's seed owes a settlement only where its tree needs one (withVersionedSeed,
// seedOwesSettlement). Its first version is the one written here, at the head the seed leaves, so
// a settlement of a tree it has nothing to write into would store nothing but the delete of the
// pending-settlement row the seed left, and would load the document's room to do it, a room that
// then stays resident until the idle sweep removes it. Such a seed records nothing owed
// (SeedText). No settlement is scheduled, and neither resumption, a room load nor Shutdown
// finds one owed.
func CreateDocument(ctx context.Context, documents API, row NewArtifact, markdown string) (model.Artifact, WrittenText, error) {
	ledger := ledgerFrom(ctx)
	tx, joined := txFromContext(ctx)
	if !joined {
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
	// The version's node, as every insert of a version writes one (WriteVersionNode), queued after
	// its block index's block nodes and held with the document's own node.
	owner, err := ReadVersionOwner(ctx, tx, artifact.ID)
	if err != nil {
		return model.Artifact{}, WrittenText{}, err
	}
	versionNode, err := WriteVersionNode(ctx, tx, owner, written.Version.Number, row.CreatedBy, written.Version.CreatedAt)
	if err != nil {
		return model.Artifact{}, WrittenText{}, err
	}
	artifact.Versions = []model.Version{written.Version}
	written.Node = graphstore.Joined(node, versionNode)
	return artifact, written, nil
}

type versionedSeedContextKey struct{}

// withVersionedSeed marks the seed made with ctx (SeedText) as CreateDocument's: its first version
// is queued in the seed's own transaction, at the head the seed leaves (WriteDocumentText), so a
// settlement of it writes no version, and the seed owes one only where its tree needs one
// (seedOwesSettlement). A seed made without the mark owes a settlement, as every seed did before
// the mark: a test's, which no caller versions, and a new issue's spec and an upload's (api's
// createIssue and storeArtifact), which schedule the settlement of every document they write.
func withVersionedSeed(ctx context.Context) context.Context {
	return context.WithValue(ctx, versionedSeedContextKey{}, true)
}

func isVersionedSeed(ctx context.Context) bool {
	versioned, _ := ctx.Value(versionedSeedContextKey{}).(bool)
	return versioned
}

// seedOwesSettlement is whether a seed of tree that its caller versions at the seed's head
// (withVersionedSeed) still owes its document a settlement: whether a settlement could write
// anything into the tree. It errs toward owing, reading the tree as each stage of a settlement
// that writes reads it: a block lacking an id, or repeating one, which the stamp gives a new one
// (pmdoc.BlockIDRepairCount, applyStamp; the parse gives every block of a written tree an id, so
// none should); any ask block, with an id or without, which the reconciliation indexes, repairs
// or flags (reconcileAskBlocks); and any check block carrying `ci_check`, which it holds to the
// four rules (reconcileCICheckBlocks), though the seed's own refusal has held it to them already
// (refuseCICheckBlocks). A check block carrying `ci_repo` carries `ci_check` too, or the seed
// refuses it (refuseCICheckText), so this counts each check block a settlement holds to the rules
// of `ci_repo`. The rest of a settlement writes nothing for such a seed: the version is the
// caller's, at the seed's head, so no content follows it (contentChangedSinceVersion); the parse
// took out every anchor mark (asUploaded), so the sweep finds none (sweepUnrecordedMarks); and a
// new document has no ask row, pending author or check result to reconcile.
func seedOwesSettlement(tree *pmdoc.Node) bool {
	return pmdoc.BlockIDRepairCount(tree) > 0 || pmdoc.HoldsAskBlock(tree) ||
		slices.ContainsFunc(checkBlockNodes(tree), func(node *pmdoc.Node) bool {
			return CarriesCICheck(CheckAttributesOf(node))
		})
}

// RecordWrittenTaskProgress records the task count of the document a write just stored, queued on
// the ledger ctx carries after the write's own version. readBack is the rendering that write
// stored, read back by its own parse (Ledger.ReadBackOf): the count reads that tree rather than
// parsing the same markdown again, and parses markdown itself when the write left none.
func RecordWrittenTaskProgress(ctx context.Context, tx pgx.Tx, artifactID string, readBack *pmdoc.Node, markdown string) error {
	if readBack != nil {
		return RecordTaskProgress(ctx, tx, artifactID, readBack)
	}
	return RecordTaskProgressMarkdown(ctx, tx, artifactID, markdown)
}

// ArtifactCreatedEventPayload is the payload of an `artifact.created` event. A version event is
// built by ArtifactVersionEventPayload wherever it is appended; a document's creation is the one
// other artifact payload, and it states what the write moved through the same helper, so both
// shapes spell the reference keys once.
func ArtifactCreatedEventPayload(artifact model.Artifact, changes model.ReferenceChanges) map[string]any {
	payload := map[string]any{"artifact": artifact}
	model.NameReferenceChanges(payload, changes)
	return payload
}
