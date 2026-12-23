package refs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const revisionSum = `coalesce(sum(r.weight), 0)::bigint`

func documentRevisionSQL(artifactExpr string) string {
	return `case when ` + artifactExpr + ` is not null then (select ` + revisionSum + ` from question_document_revisions r where r.artifact_id = ` + artifactExpr + `) else 0::bigint end`
}

func ownerRevisionSQL(issueExpr, artifactExpr string) string {
	return `case when ` + issueExpr + ` is not null then (select ` + revisionSum + ` from question_owner_revisions r where r.issue_key = ` + issueExpr + ` and r.issue_key is not null)
		when ` + artifactExpr + ` is not null then (select ` + revisionSum + ` from question_owner_revisions r where r.artifact_id = ` + artifactExpr + ` and r.artifact_id is not null)
		else 0::bigint end`
}

func projectRevisionSQL(projectExpr string) string {
	return `case when ` + projectExpr + ` is not null then (select ` + revisionSum + ` from question_project_revisions r where r.project_key = ` + projectExpr + `) else 0::bigint end`
}

// QuestionMapRevisionKeys are the keys a set of question-map validators holds, each kind on its
// own: the documents a map is of or reads a copy from, the issues and the documents that own a
// map's source, and the projects of the maps' documents.
type QuestionMapRevisionKeys struct {
	Documents      []string
	OwnerIssues    []string
	OwnerArtifacts []string
	Projects       []string
}

// QuestionMapRevisions is the kept revision of each key a QuestionMapRevisionKeys names, by kind
// and key. A key no row holds is absent, and reads as revision 0, as a map's own statements read
// it (revisionSum).
type QuestionMapRevisions struct {
	Documents      map[string]int64
	OwnerIssues    map[string]int64
	OwnerArtifacts map[string]int64
	Projects       map[string]int64
}

const questionMapRevisionsQuery = `
		select 'd'::text as kind, r.artifact_id::text as key, ` + revisionSum + ` as rev
		from question_document_revisions r
		where r.artifact_id = any($1::uuid[])
		group by r.artifact_id
		union all
		select 'oi'::text, r.issue_key, ` + revisionSum + `
		from question_owner_revisions r
		where r.issue_key = any($2::text[]) and r.issue_key is not null
		group by r.issue_key
		union all
		select 'oa'::text, r.artifact_id::text, ` + revisionSum + `
		from question_owner_revisions r
		where r.artifact_id = any($3::uuid[]) and r.artifact_id is not null
		group by r.artifact_id
		union all
		select 'p'::text, r.project_key, ` + revisionSum + `
		from question_project_revisions r
		where r.project_key = any($4::text[])
		group by r.project_key
	`

// ReadQuestionMapRevisions reads the kept revision of every key keys names in one statement over
// the three question-map revision tables alone, which is all a question-map validator's check
// reads before it answers 304. It answers no node: the keys are the ones a sealed tag holds, which
// a read of the map for its reader put there.
func ReadQuestionMapRevisions(ctx context.Context, q store.Queryer, keys QuestionMapRevisionKeys) (QuestionMapRevisions, error) {
	rows, err := q.Query(ctx, questionMapRevisionsQuery, keys.Documents, keys.OwnerIssues, keys.OwnerArtifacts, keys.Projects)
	if err != nil {
		return QuestionMapRevisions{}, fmt.Errorf("read question-map revisions: %w", err)
	}
	defer rows.Close()
	revisions := QuestionMapRevisions{
		Documents:      map[string]int64{},
		OwnerIssues:    map[string]int64{},
		OwnerArtifacts: map[string]int64{},
		Projects:       map[string]int64{},
	}
	for rows.Next() {
		var kind, key string
		var rev int64
		if err := rows.Scan(&kind, &key, &rev); err != nil {
			return QuestionMapRevisions{}, fmt.Errorf("scan question-map revision: %w", err)
		}
		switch kind {
		case "d":
			revisions.Documents[key] = rev
		case "oi":
			revisions.OwnerIssues[key] = rev
		case "oa":
			revisions.OwnerArtifacts[key] = rev
		case "p":
			revisions.Projects[key] = rev
		}
	}
	if err := rows.Err(); err != nil {
		return QuestionMapRevisions{}, fmt.Errorf("read question-map revisions: %w", err)
	}
	return revisions, nil
}

// CopySourceDoc is one document a copy block of a question map is read from, with its kept
// revision at the map's snapshot.
type CopySourceDoc struct {
	ArtifactID string
	Rev        int64
}

// QuestionMapMeta is a document's question map together with the revision and copy-source metadata
// the question map's validator (api's question_map_etag.go) needs, read in the same statements as
// the map.
type QuestionMapMeta struct {
	Questions            map[string]text.Ref
	Stored               bool
	Visible              bool
	Slug, Name           string
	DeletedAt            *time.Time
	DeletedBy            *model.Actor
	DocumentRev          int64
	OwnerIssueKey        string
	OwnerArtifactID      string
	OwnerRev             int64
	ProjectKey           string
	ProjectRev           int64
	CopySourceDocs       []CopySourceDoc
	NoTagOpeningLineOnly bool
	NoTagUnbackedCopy    bool

	document      string
	pendingCopies []pendingCopy
}

type pendingCopy struct {
	ask    string
	blocks []string
}

// HasPendingCopies is whether the map holds a copied block with no ask of its own whose source
// ask QuestionMapCopies has still to read.
func (m QuestionMapMeta) HasPendingCopies() bool {
	return len(m.pendingCopies) > 0
}

func (m QuestionMapMeta) deleted() bool {
	return m.DeletedAt != nil && m.DeletedBy != nil
}

// QuestionMap is the question map of the document doc: each question block id its latest version
// declares (a `:::ask{#id …}` block outside fenced and indented code, pmdoc.QuestionBlocks) to the
// reference a `dispatch://` address of its ask makes, as text.Extract reads that address, so a
// `#id` edge is stored as that address's edge is. The ask is the row settlement made for the block
// on doc, or, for a copied block, the ask its block node's copied_from tuple names, which
// settlement states (docs' claimCopies), or, for a block whose node holds none - a copy no
// settlement of this build has claimed yet, in a version the release before wrote - the ask its
// opening line names as copied_from. A block with neither (not settled yet) is absent. It reads
// the latest version's text line by line for its blocks (pmdoc.QuestionBlocks), never parsing the
// document into a tree, and takes no lock.
//
// The map is the document's as the reading transaction leaves it: the version and the block asks
// it has queued and not written yet are read from what those statements write (Pending), since
// no read of the tables answers for them. A `#id` naming a block of the very version being
// written, or one whose ask the same transaction opens - settlement makes the ask of every new
// question block of an edit in one transaction - resolves to the ask it will name once the write
// phase has run, and so does a copy whose opening line in that version names its source: the
// line comes before its node's copied_from tuple, which the same write phase claims after.
//
// It costs one statement: whether who may see the document, its latest version and the asks of
// its blocks are read together. A copied block with no ask of its own is left to a second
// statement, QuestionMapCopies, which reads the ask it names: the map answers such a block as a
// pending copy (HasPendingCopies) and holds no question for it until then. A caller that needs
// the map and its validator of one snapshot sends that statement in the same repeatable-read
// transaction. A read whose transaction has queued a text that declares no question block
// answers no question and sends no statement.
//
// It answers for who. A document who may not see has no question, as one no row holds has none,
// so not even its block ids are answered, and an ask who may not see is no question of it, nor is
// a copied ask whose own document who may not see. A document its delete marked answers no
// question either, whoever reads it, and reads no copied ask: its caller refuses one who may see
// by the mark (DeletedAt and DeletedBy, which api's artifactDeletedError reads). The asks this
// transaction has queued are the writer's own, read by the index for no person.
//
// cache keeps the parsed blocks of the versions the read meets (DefaultQuestionBlocksCache, or a
// test's own), and must not be nil.
func QuestionMap(ctx context.Context, q store.Queryer, who model.Actor, doc string, cache *QuestionBlocksCache) (QuestionMapMeta, error) {
	return documentQuestions(ctx, q, &who, doc, cache)
}

// QuestionMapCopies is meta, a map QuestionMap read for who, with the asks of its pending copies
// read, in one statement over q, and entered under the blocks that copy them: the document each
// source ask stands on and its revision enter CopySourceDocs whether or not who may see the ask
// or that document, since a tag must move with them, while only an ask who may see, on a
// document who may see, enters Questions. A map with no pending copy sends nothing. It fills
// meta's Questions in place.
func QuestionMapCopies(ctx context.Context, q store.Queryer, who model.Actor, meta QuestionMapMeta) (QuestionMapMeta, error) {
	return copiedQuestions(ctx, q, &who, meta)
}

func questionMap(ctx context.Context, q store.Queryer, who *model.Actor, doc string, cache *QuestionBlocksCache) (QuestionMapMeta, error) {
	meta, err := documentQuestions(ctx, q, who, doc, cache)
	if err != nil {
		return QuestionMapMeta{}, err
	}
	return copiedQuestions(ctx, q, who, meta)
}

func documentQuestions(ctx context.Context, q store.Queryer, who *model.Actor, doc string, cache *QuestionBlocksCache) (QuestionMapMeta, error) {
	if cache == nil {
		panic("refs: a question-map read takes a QuestionBlocksCache: DefaultQuestionBlocksCache, or a test's own")
	}
	cacheKey := doc
	if canonical, ok := canonicalUUID(doc); ok {
		cacheKey = canonical
	}
	pending := pendingOf(ctx)
	markdown, queued := "", false
	if pending != nil {
		markdown, queued = pending.PendingMarkdown(doc)
	}
	var blocks []pmdoc.QuestionBlock
	if queued {
		cache.recordParse()
		if blocks = pmdoc.QuestionBlocks(markdown); len(blocks) == 0 {
			return QuestionMapMeta{}, nil
		}
	}
	var args queryArgs
	key := args.param(doc)
	var (
		cachedNumbers []int32
		cachedStamps  []int64
		cachedByNum   map[int32]cachedVersionBlocks
		latestSelect  string
		latestJoin    string
	)
	if queued {
		latestSelect = `null::integer, 0::bigint, false, null::text`
	} else {
		cachedNumbers, cachedStamps, cachedByNum = cache.snapshot(cacheKey)
		numParam := args.param(cachedNumbers)
		stampParam := args.param(cachedStamps)
		skipped := `not dv.visible`
		if who != nil {
			skipped += ` or (a_deletion.deleted_at is not null and a_deletion.deleted_by is not null)`
		}
		latestSelect = `v.number, coalesce(vs.stamp, 0)::bigint, coalesce(vs.own, false),
			case when v.number is null or ` + skipped + ` then null::text
			     when not coalesce(vs.own, false) and exists (
			         select 1 from unnest(` + numParam + `::int[], ` + stampParam + `::bigint[]) as cached(number, stamp)
			         where cached.number = v.number and cached.stamp = coalesce(vs.stamp, 0)
			     ) then null::text
			     else (select ` + versions.TextOf("t") + ` from artifact_versions t
			           where t.artifact_id = d.id and t.number = v.number) end`
		latestJoin = `
		left join lateral (
			select av.number
			from artifact_versions av
			where av.artifact_id = d.id and ` + versions.IsWhole("av") + `
			order by av.number desc
			limit 1
		) v on true
		left join lateral (
			select coalesce(sum(vr.weight), 0)::bigint as stamp,
			       coalesce(bool_or(vr.xid = pg_current_xact_id_if_assigned()), false) as own
			from question_version_revisions vr
			where v.number is not null and vr.artifact_id = d.id and vr.number = v.number
		) vs on true`
	}
	docVisible := args.visible(who, "artifact", `a.ref_key`)
	askVisible := args.andVisible(who, "ask", `k.id::text`)
	var (
		visible, stored              bool
		project, docIssueKey         *string
		slug, name                   string
		deletedAt                    *time.Time
		deletedBy                    []byte
		docRev, ownerRev, projectRev int64
		versionNumber                *int32
		versionStamp                 int64
		versionOwn                   bool
		storedMarkdown               *string
		blockIDs, askIDs             []string
		issueKeys                    []*string
		copiedBlockIDs, copiedAskIDs []string
	)
	if err := q.QueryRow(ctx, `
		select dv.visible, a.id is not null, a.project_key, coalesce(a.slug, ''),
		       a.issue_key, coalesce(a.name, ''), a_deletion.deleted_at, a_deletion.deleted_by,
		       `+documentRevisionSQL(`d.id`)+`,
		       `+ownerRevisionSQL(`a.issue_key`, `case when a.issue_key is null then a.id end`)+`,
		       `+projectRevisionSQL(`a.project_key`)+`,
		       `+latestSelect+`,
		       coalesce(b.block_ids, '{}'), coalesce(b.ids, '{}'), coalesce(b.issue_keys, '{}'),
		       coalesce(cp.block_ids, '{}'), coalesce(cp.ask_ids, '{}')
		from (values (`+key+`::uuid)) d (id)
		left join artifacts a on a.id = d.id
		left join artifact_deletions a_deletion on a_deletion.artifact_id = a.id
		cross join lateral (select `+docVisible+` as visible) dv`+latestJoin+`
		cross join lateral (
			select array_agg(k.block_id order by k.block_id) as block_ids,
			       array_agg(k.id::text order by k.block_id) as ids,
			       array_agg(k.issue_key order by k.block_id) as issue_keys
			from asks k
			where k.block_artifact_id = d.id and k.block_id is not null`+askVisible+`
		) b
		cross join lateral (
			select array_agg(db.block_id order by db.block_id, c.to_id) as block_ids,
			       array_agg(c.to_id order by db.block_id, c.to_id) as ask_ids
			from document_blocks db
			`+copiedFromTupleJoin("db")+`
			where db.artifact_id = d.id and db.node_address is not null and c.asserted
		) cp`, args.values...).Scan(
		&visible, &stored, &project, &slug, &docIssueKey, &name, &deletedAt, &deletedBy,
		&docRev, &ownerRev, &projectRev,
		&versionNumber, &versionStamp, &versionOwn, &storedMarkdown,
		&blockIDs, &askIDs, &issueKeys, &copiedBlockIDs, &copiedAskIDs,
	); err != nil {
		return QuestionMapMeta{}, fmt.Errorf("read the question map of document %s: %w", doc, err)
	}
	meta := QuestionMapMeta{
		Stored:      stored,
		Visible:     stored && visible,
		Slug:        slug,
		Name:        name,
		DocumentRev: docRev,
		OwnerRev:    ownerRev,
		ProjectRev:  projectRev,
		document:    doc,
	}
	var err error
	if meta.DeletedAt, meta.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return QuestionMapMeta{}, fmt.Errorf("decode the deleted mark of document %s: %w", doc, err)
	}
	if docIssueKey != nil {
		meta.OwnerIssueKey = *docIssueKey
	} else if stored {
		meta.OwnerArtifactID = cacheKey
	}
	if project != nil {
		meta.ProjectKey = *project
	}
	if !stored {
		cache.dropDocument(cacheKey)
	}
	if who != nil && (!stored || !visible || meta.deleted()) {
		return meta, nil
	}
	if !queued {
		if versionNumber == nil {
			return meta, nil
		}
		var err error
		if blocks, err = cache.versionBlocks(cacheKey, *versionNumber, versionStamp, storedMarkdown, !versionOwn && stored, cachedByNum); err != nil {
			return QuestionMapMeta{}, err
		}
		if len(blocks) == 0 {
			return meta, nil
		}
	}
	questions := map[string]text.Ref{}
	if stored {
		declared := make(map[string]struct{}, len(blocks))
		for _, block := range blocks {
			declared[block.ID] = struct{}{}
		}
		for index, blockID := range blockIDs {
			if _, isDeclared := declared[blockID]; isDeclared {
				questions[blockID] = questionRef(askIDs[index], issueKeys[index], project, slug)
			}
		}
		if pending != nil {
			for _, ask := range pending.PendingBlockAsks(doc) {
				if _, isDeclared := declared[ask.BlockID]; isDeclared {
					questions[ask.BlockID] = questionRef(ask.ID, ask.IssueKey, project, slug)
				}
			}
		}
	}
	meta.Questions = questions
	stated := make(map[string]string, len(copiedBlockIDs))
	for index, blockID := range copiedBlockIDs {
		if ask, ok := canonicalUUID(copiedAskIDs[index]); ok {
			stated[blockID] = ask
		}
	}
	copyOf := map[string]int{}
	for _, block := range blocks {
		if _, own := questions[block.ID]; own {
			continue
		}
		source := block.CopiedFrom
		if copied, held := stated[block.ID]; held && (!queued || source == "") {
			source = copied
		} else if source != "" {
			meta.NoTagOpeningLineOnly = true
			if canonical, ok := canonicalUUID(source); ok {
				source = canonical
			} else {
				meta.NoTagUnbackedCopy = true
				continue
			}
		}
		if source == "" {
			continue
		}
		index, listed := copyOf[source]
		if !listed {
			index = len(meta.pendingCopies)
			copyOf[source] = index
			meta.pendingCopies = append(meta.pendingCopies, pendingCopy{ask: source})
		}
		meta.pendingCopies[index].blocks = append(meta.pendingCopies[index].blocks, block.ID)
	}
	return meta, nil
}

var copySourceDocument = `coalesce(` + askDocuments("k") + `)`

func copiedQuestions(ctx context.Context, q store.Queryer, who *model.Actor, meta QuestionMapMeta) (QuestionMapMeta, error) {
	if len(meta.pendingCopies) == 0 {
		return meta, nil
	}
	sources := make([]string, len(meta.pendingCopies))
	for index, copied := range meta.pendingCopies {
		sources[index] = copied.ask
	}
	var args queryArgs
	askVisible := args.visible(who, "ask", `k.id::text`)
	docVisible := args.visible(who, "artifact", `a.ref_key`)
	sourceIDs := args.param(sources)
	copied, copyDocs, found, unbacked, err := scanCopiedQuestions(q.Query(ctx, `
		select k.id::text,
		       k.issue_key,
		       a.id::text,
		       a.project_key,
		       coalesce(a.slug, ''),
		       `+documentRevisionSQL(`a.id`)+`,
		       `+askVisible+`,
		       `+docVisible+`
		from asks k
		left join artifacts a on a.id = `+copySourceDocument+`
		where k.id = any(`+sourceIDs+`::uuid[])`, args.values...))
	if err != nil {
		return QuestionMapMeta{}, fmt.Errorf("read the copied questions of document %s: %w", meta.document, err)
	}
	if unbacked || found < len(sources) {
		meta.NoTagUnbackedCopy = true
	}
	if len(copyDocs) > 0 {
		meta.CopySourceDocs = make([]CopySourceDoc, 0, len(copyDocs))
		for artifactID, rev := range copyDocs {
			meta.CopySourceDocs = append(meta.CopySourceDocs, CopySourceDoc{ArtifactID: artifactID, Rev: rev})
		}
		slices.SortFunc(meta.CopySourceDocs, func(left, right CopySourceDoc) int {
			return cmp.Compare(left.ArtifactID, right.ArtifactID)
		})
	}
	for _, source := range meta.pendingCopies {
		ref, ok := copied[source.ask]
		if !ok {
			continue
		}
		for _, blockID := range source.blocks {
			meta.Questions[blockID] = ref
		}
	}
	meta.pendingCopies = nil
	return meta, nil
}

func copiedFromTupleJoin(alias string) string {
	return `cross join lateral (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.asserted`,
		`t.from_kind = `+alias+`.node_kind and t.from_id = `+alias+`.node_address and t.kind = '`+graphstore.TupleCopiedFrom+`'
			  and t.to_kind = '`+graphstore.KindAsk+`'`) + `
		) c`
}

// BlockCopiedFrom is the copied_from a block's node holds as it stands now: the node the
// document's block index names for the block (document_blocks.node_address), and the ask that
// node's copied_from tuple names.
type BlockCopiedFrom struct {
	Node, Ask string
}

// DocumentCopiedFrom is, for every block of document doc whose row in the document's block index
// names a node, whatever the block's type now, the copied_from each such node holds as it stands
// now (graphstore.TupleCopiedFrom, graphstore.CurrentTupleRead), keyed by block id, with the node
// the row names. Settlement reads it once, in its read phase, before its own block index is
// written, to retract the copied_from of each block that is no longer an ask block (docs'
// claimCopies): one a person retyped. A block a version drops has its row deleted and its
// copied_from retracted by the index pass of that version (heldCopiedFrom), so it needs no read of
// the rows.
func DocumentCopiedFrom(ctx context.Context, q store.Queryer, doc string) (map[string]BlockCopiedFrom, error) {
	rows, err := q.Query(ctx, `
		select d.block_id, d.node_address, c.to_id
		from document_blocks d
		`+copiedFromTupleJoin("d")+`
		where d.artifact_id = $1::uuid and d.node_address is not null and c.asserted
	`, doc)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stated := map[string]BlockCopiedFrom{}
	for rows.Next() {
		var block, node, ask string
		if err := rows.Scan(&block, &node, &ask); err != nil {
			return nil, err
		}
		if id, ok := canonicalUUID(ask); ok {
			stated[block] = BlockCopiedFrom{Node: node, Ask: id}
		}
	}
	return stated, rows.Err()
}

// AskRef is the `dispatch://` address of one ask a question map holds, as every writer of an
// ask's address writes it (itemRef): under its issue, or under the project document that owns
// it. It is "" for an ask no address names - one on an agent conversation's document - which is
// still the ask the `#id` names, stored as the edge its id makes.
func AskRef(ref text.Ref) string {
	if ref.IssueKey != "" {
		return itemRef("ask", &ref.IssueKey, "", "", ref.ID)
	}
	return itemRef("ask", nil, ref.Project, ref.Document, ref.ID)
}

func scanCopiedQuestions(rows pgx.Rows, err error) (visible map[string]text.Ref, copyDocs map[string]int64, found int, unbacked bool, scanErr error) {
	if err != nil {
		return nil, nil, 0, false, err
	}
	defer rows.Close()
	visible = map[string]text.Ref{}
	copyDocs = map[string]int64{}
	for rows.Next() {
		var askID, slug string
		var issueKey, docID, project *string
		var docRev int64
		var askVisible, docVisible bool
		if err := rows.Scan(&askID, &issueKey, &docID, &project, &slug, &docRev, &askVisible, &docVisible); err != nil {
			return nil, nil, 0, false, err
		}
		found++
		if docID == nil {
			unbacked = true
		} else {
			copyDocs[*docID] = docRev
		}
		if askVisible && docVisible {
			visible[askID] = questionRef(askID, issueKey, project, slug)
		}
	}
	return visible, copyDocs, found, unbacked, rows.Err()
}

func questionRef(id string, issueKey, project *string, slug string) text.Ref {
	ref := text.Ref{Kind: "ask", ID: id}
	if issueKey != nil {
		ref.IssueKey = *issueKey
	} else if project != nil {
		ref.Project, ref.Document = *project, slug
	}
	return ref
}
