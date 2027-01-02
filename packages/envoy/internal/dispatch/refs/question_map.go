package refs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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

type QuestionMapRevisionKeys struct {
	Documents      []string
	OwnerIssues    []string
	OwnerArtifacts []string
	Projects       []string
}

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

type CopySourceDoc struct {
	ArtifactID string
	Rev        int64
}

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
	version       int
	declared      []pmdoc.QuestionBlock
	pendingCopies []pendingCopy
}

type pendingCopy struct {
	ask    string
	blocks []string
}

func (m QuestionMapMeta) HasPendingCopies() bool {
	return len(m.pendingCopies) > 0
}

// Of is the document that the map was read for.
func (m QuestionMapMeta) Of() string { return m.document }

// InText lists the questions in the order of the text.
func (m QuestionMapMeta) InText() []displaymodel.ReferenceQuestion {
	questions := make([]displaymodel.ReferenceQuestion, 0, len(m.Questions))
	for _, block := range m.declared {
		if ask, asked := m.Questions[block.ID]; asked {
			questions = append(questions, questionOf(block.ID, ask))
		}
	}
	return questions
}

func questionOf(block string, ask text.Ref) displaymodel.ReferenceQuestion {
	return displaymodel.ReferenceQuestion{BlockID: block, Ask: ask.ID, Reference: AskRef(ask)}
}

func (m QuestionMapMeta) deleted() bool {
	return m.DeletedAt != nil && m.DeletedBy != nil
}

func QuestionMap(ctx context.Context, q store.Queryer, who model.Actor, doc string, cache *QuestionBlocksCache) (QuestionMapMeta, error) {
	return documentQuestions(ctx, q, &who, doc, cache)
}

// QuestionMapSeen reads the map of a document and what caller may see in one statement.
func QuestionMapSeen(ctx context.Context, q store.Queryer, caller model.Actor, doc string, cache *QuestionBlocksCache) (QuestionMapMeta, model.Viewer, error) {
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return QuestionMapMeta{}, model.Viewer{}, err
	}
	who := caller.Recorded()
	read, send := documentQuestionsStatement(ctx, q, &who, doc, cache, mapSight{credential: credential})
	if !send {
		return QuestionMapMeta{}, model.Viewer{}, nil
	}
	return read.scanSeen(read.row)
}

// QueueQuestionMapJudged reads the map of a document as caller sees it, and what caller may see, in one
// statement. A document that caller may not see reads as one that is not stored, and a question that caller
// may not see is left out.
func QueueQuestionMapJudged(ctx context.Context, b *pgx.Batch, caller model.Actor, doc string, cache *QuestionBlocksCache, meta *QuestionMapMeta, viewer *model.Viewer) error {
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return err
	}
	who := caller.Recorded()
	read, send := documentQuestionsStatement(ctx, nil, &who, doc, cache, mapSight{credential: credential, judges: true})
	if !send {
		*meta = QuestionMapMeta{}
		return nil
	}
	b.Queue(read.sql, read.args...).QueryRow(func(row pgx.Row) (err error) {
		*meta, *viewer, err = read.scanSeen(row)
		return err
	})
	return nil
}

// QuestionMapCopies reads the questions that the document's blocks were copied from, into the map of the
// document's own. A source that reads may not see stands as one that no row holds.
func QuestionMapCopies(ctx context.Context, q store.Queryer, reads model.Viewer, who model.Actor, meta QuestionMapMeta) (QuestionMapMeta, error) {
	return copiedQuestions(ctx, q, reads, &who, meta)
}

func QueueQuestionMap(ctx context.Context, b *pgx.Batch, who model.Actor, doc string, cache *QuestionBlocksCache, meta *QuestionMapMeta) {
	read, send := documentQuestionsStatement(ctx, nil, &who, doc, cache, mapSight{})
	if !send {
		*meta = QuestionMapMeta{}
		return
	}
	b.Queue(read.sql, read.args...).QueryRow(func(row pgx.Row) error {
		var err error
		*meta, err = read.scan(row)
		return err
	})
}

// QueueQuestionMapCopies is QuestionMapCopies in a batch.
func QueueQuestionMapCopies(b *pgx.Batch, reads model.Viewer, who model.Actor, meta *QuestionMapMeta) {
	read, send := copiedQuestionsStatement(context.Background(), nil, reads, &who, *meta)
	if !send {
		return
	}
	b.Queue(read.sql, read.args...).Query(func(rows pgx.Rows) error {
		var err error
		*meta, err = enterCopiedQuestions(*meta, rows, nil)
		return err
	})
}

func questionMap(ctx context.Context, q store.Queryer, doc string, cache *QuestionBlocksCache) (QuestionMapMeta, error) {
	meta, err := documentQuestions(ctx, q, nil, doc, cache)
	if err != nil {
		return QuestionMapMeta{}, err
	}
	return copiedQuestions(ctx, q, *model.ServerViewer, nil, meta)
}

func documentQuestions(ctx context.Context, q store.Queryer, who *model.Actor, doc string, cache *QuestionBlocksCache) (QuestionMapMeta, error) {
	read, send := documentQuestionsStatement(ctx, q, who, doc, cache, mapSight{})
	if !send {
		return QuestionMapMeta{}, nil
	}
	return read.scan(read.row)
}

// mapSight is the caller's access in the statement of a map. With a credential the statement works the
// access out and gives it back. Where it judges, it also holds the document and each question to it.
type mapSight struct {
	credential []byte
	judges     bool
}

type documentQuestionsRead struct {
	who           *model.Actor
	sight         mapSight
	doc, cacheKey string
	cache         *QuestionBlocksCache
	pending       Pending
	queued        bool
	blocks        []pmdoc.QuestionBlock
	cachedByNum   map[int32]cachedVersionBlocks
	sql           string
	args          []any
	row           pgx.Row
}

func (r *documentQuestionsRead) query(ctx context.Context, q store.Queryer, sql string, args []any) {
	r.sql, r.args = sql, args
	if q != nil {
		r.row = q.QueryRow(ctx, sql, args...)
	}
}

func documentQuestionsStatement(ctx context.Context, q store.Queryer, who *model.Actor, doc string, cache *QuestionBlocksCache, sight mapSight) (documentQuestionsRead, bool) {
	if cache == nil {
		panic("refs: a question-map read takes a QuestionBlocksCache: DefaultQuestionBlocksCache, or a test's own")
	}
	cache = cache.testHooks.aroundRead(cache)
	read := documentQuestionsRead{who: who, sight: sight, doc: doc, cacheKey: doc, cache: cache, pending: pendingOf(ctx)}
	if canonical, ok := canonicalUUID(doc); ok {
		read.cacheKey = canonical
	}
	markdown := ""
	if read.pending != nil {
		markdown, read.queued = read.pending.PendingMarkdown(doc)
	}
	if read.queued {
		cache.testHooks.beforeParse()
		if read.blocks = pmdoc.QuestionBlocks(markdown); len(read.blocks) == 0 {
			return documentQuestionsRead{}, false
		}
	}
	var args queryArgs
	key := args.param(doc)
	var (
		cachedNumbers []int32
		cachedStamps  []int64
		latestSelect  string
		latestJoin    string
	)
	if read.queued {
		latestSelect = `null::integer, 0::bigint, false, null::text`
	} else {
		cachedNumbers, cachedStamps, read.cachedByNum = cache.snapshot(read.cacheKey, pmdoc.ServedSchema())
		numParam := args.param(cachedNumbers)
		stampParam := args.param(cachedStamps)
		skipped := `a.id is null or not dv.visible`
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
	with, from, seen, argument := "", "", "", ""
	if sight.credential != nil {
		with = `with sight as materialized (select ` + access.ResolveArgumentSQL(args.param(sight.credential)) + ` as arg)`
		from, argument = `sight cross join `, `, sight.arg`
	}
	if sight.judges {
		seen = ` and ` + access.DocumentClause("a", "sight.arg")
		askVisible += ` and ` + access.ItemClause("k", "sight.arg")
	}
	read.query(ctx, q, with+`
		select dv.visible, a.id is not null, a.project_key, coalesce(a.slug, ''),
		       a.issue_key, coalesce(a.name, ''), a_deletion.deleted_at, a_deletion.deleted_by,
		       `+documentRevisionSQL(`d.id`)+`,
		       `+ownerRevisionSQL(`a.issue_key`, `case when a.issue_key is null then a.id end`)+`,
		       `+projectRevisionSQL(`a.project_key`)+`,
		       `+latestSelect+`,
		       coalesce(b.block_ids, '{}'), coalesce(b.ids, '{}'), coalesce(b.issue_keys, '{}'),
		       coalesce(cp.block_ids, '{}'), coalesce(cp.ask_ids, '{}')`+argument+`
		from `+from+`(values (`+key+`::uuid)) d (id)
		left join artifacts a on a.id = d.id`+seen+`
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
		) cp`, args.values)
	return read, true
}

func (r documentQuestionsRead) scanSeen(row pgx.Row) (QuestionMapMeta, model.Viewer, error) {
	var argument []byte
	meta, err := r.scan(row, &argument)
	if err != nil {
		return QuestionMapMeta{}, model.Viewer{}, err
	}
	viewer, err := access.ArgumentViewer(argument)
	return meta, viewer, err
}

func (r documentQuestionsRead) scan(row pgx.Row, extra ...any) (QuestionMapMeta, error) {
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
	if err := row.Scan(append([]any{
		&visible, &stored, &project, &slug, &docIssueKey, &name, &deletedAt, &deletedBy,
		&docRev, &ownerRev, &projectRev,
		&versionNumber, &versionStamp, &versionOwn, &storedMarkdown,
		&blockIDs, &askIDs, &issueKeys, &copiedBlockIDs, &copiedAskIDs,
	}, extra...)...); err != nil {
		return QuestionMapMeta{}, fmt.Errorf("read the question map of document %s: %w", r.doc, err)
	}
	meta := QuestionMapMeta{
		Stored:      stored,
		Visible:     stored && visible,
		Slug:        slug,
		Name:        name,
		DocumentRev: docRev,
		OwnerRev:    ownerRev,
		ProjectRev:  projectRev,
		document:    r.doc,
	}
	var err error
	if meta.DeletedAt, meta.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return QuestionMapMeta{}, fmt.Errorf("decode the deleted mark of document %s: %w", r.doc, err)
	}
	if docIssueKey != nil {
		meta.OwnerIssueKey = *docIssueKey
	} else if stored {
		meta.OwnerArtifactID = r.cacheKey
	}
	if project != nil {
		meta.ProjectKey = *project
	}
	if !stored && !r.sight.judges {
		r.cache.dropDocument(r.cacheKey)
	}
	if r.who != nil && (!stored || !visible || meta.deleted()) {
		return meta, nil
	}
	blocks := r.blocks
	if !r.queued {
		if versionNumber == nil {
			return meta, nil
		}
		meta.version = int(*versionNumber)
		var err error
		if blocks, err = r.cache.versionBlocks(r.cacheKey, *versionNumber, versionStamp, storedMarkdown, !versionOwn && stored, r.cachedByNum); err != nil {
			return QuestionMapMeta{}, err
		}
		if len(blocks) == 0 {
			return meta, nil
		}
	}
	meta.declared = blocks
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
		if r.pending != nil {
			for _, ask := range r.pending.PendingBlockAsks(r.doc) {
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
		if copied, held := stated[block.ID]; held && (!r.queued || source == "") {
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

func copiedQuestions(ctx context.Context, q store.Queryer, reads model.Viewer, who *model.Actor, meta QuestionMapMeta) (QuestionMapMeta, error) {
	read, send := copiedQuestionsStatement(ctx, q, reads, who, meta)
	if !send {
		return meta, nil
	}
	return enterCopiedQuestions(meta, read.rows, read.err)
}

type copiedQuestionsRead struct {
	sql  string
	args []any
	rows pgx.Rows
	err  error
}

func (r *copiedQuestionsRead) query(ctx context.Context, q store.Queryer, sql string, args []any) {
	r.sql, r.args = sql, args
	if q != nil {
		r.rows, r.err = q.Query(ctx, sql, args...)
	}
}

func copiedQuestionsStatement(ctx context.Context, q store.Queryer, reads model.Viewer, who *model.Actor, meta QuestionMapMeta) (copiedQuestionsRead, bool) {
	if len(meta.pendingCopies) == 0 {
		return copiedQuestionsRead{}, false
	}
	sources := make([]string, len(meta.pendingCopies))
	for index, copied := range meta.pendingCopies {
		sources[index] = copied.ask
	}
	var args queryArgs
	askVisible := args.visible(who, "ask", `k.id::text`)
	docVisible := args.visible(who, "artifact", `a.ref_key`)
	sourceIDs := args.param(sources)
	seen := ""
	if !access.SeesEveryRow(reads) {
		viewer := args.viewer(reads)
		seen = ` and ` + access.ItemClause("k", viewer) + ` and (a.id is null or ` + access.DocumentClause("a", viewer) + `)`
	}
	var read copiedQuestionsRead
	read.query(ctx, q, `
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
		where k.id = any(`+sourceIDs+`::uuid[])`+seen, args.values)
	return read, true
}

func enterCopiedQuestions(meta QuestionMapMeta, rows pgx.Rows, err error) (QuestionMapMeta, error) {
	copied, copyDocs, found, unbacked, err := scanCopiedQuestions(rows, err)
	if err != nil {
		return QuestionMapMeta{}, fmt.Errorf("read the copied questions of document %s: %w", meta.document, err)
	}
	if unbacked || found < len(meta.pendingCopies) {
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

type BlockCopiedFrom struct {
	Node, Ask string
}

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
