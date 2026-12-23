package refstest

import "github.com/sjawhar/envoy/internal/dispatch/versions"

// The statements of this file are each reader of a document's block texts as main has it at
// commit e4cb76f8 of cybermonklabs/legion, frozen: the oracle a read under the block-text rule is
// held to, since each reads document_block_texts by name, as every build before the rule does,
// where this build's readers read the view document_block_history. Each says which reader it
// copies, what it binds and what it answers. They never follow an edit to the reader they copy,
// which is what they exist to be compared with. A statement main builds from Go values is written
// with main's values in place; where main writes in a visibility predicate, which reads
// graph_nodes alone and no block text, the statement is a func that takes the predicate as refs
// renders it, since this package imports nothing of refs.

// MainE4cb76f8BlockTextAt is the statement of refs.BlockTextAt (internal/dispatch/refs/block_texts.go,
// BlockTextAt) as main has it at commit e4cb76f8 of cybermonklabs/legion, frozen: the oracle a
// pinned read of a block text under the block-text rule is held to, which reads
// document_block_texts by name as every build before the rule does. It binds the document as $1,
// the block as $2 and the version as $3, and answers whether the document has the version, whether
// a block-aware build indexed it, the document's earliest indexed version, the block's latest text
// at or before the version, and the latest version that recorded the block deleted; main's
// BlockTextAt answers no text where the version is not indexed.
const MainE4cb76f8BlockTextAt = `
		select exists (select 1 from artifact_versions where artifact_id = $1 and number = $3),
		       exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $3),
		       (select min(version) from document_indexed_versions where artifact_id = $1),
		       (select text from document_block_texts where artifact_id = $1 and block_id = $2 and version <= $3
		        order by version desc limit 1),
		       (select max(version) from document_block_texts where artifact_id = $1 and block_id = $2 and text is null)
	`

// MainE4cb76f8BlockTextsUpsert is the statement with which refs.BlockIndexing.Queue
// (internal/dispatch/refs/blocks.go) records a version's block texts as main has it at commit
// e4cb76f8 of cybermonklabs/legion, frozen: what a build of an earlier release runs against
// document_block_texts, directly, during an overlap or after a rollback. It binds the document as
// $1, the version as $2, and the block ids and their texts (null for a deletion) as $3 and $4.
const MainE4cb76f8BlockTextsUpsert = `
			insert into document_block_texts (artifact_id, block_id, version, text)
			select $1::uuid, t.id, $2, t.text from unnest($3::text[], $4::text[]) as t (id, text)
			on conflict (artifact_id, block_id, version) do update set text = excluded.text
		`

// MainE4cb76f8CurrentBlockText is the statement of refs.CurrentBlockText
// (internal/dispatch/refs/block_texts.go, CurrentBlockText) at e4cb76f8. It binds the document as
// $1 and the block as $2, and answers one row: the text of the block's latest row, null where that
// row recorded the block deleted or the block has none, which main's CurrentBlockText answers as
// "".
const MainE4cb76f8CurrentBlockText = `
		select (select text from document_block_texts where artifact_id = $1 and block_id = $2
		        order by version desc limit 1)
	`

// MainE4cb76f8BlockFirstVersion is blockFirstVersion (internal/dispatch/refs/blocks.go) at
// e4cb76f8, the left join lateral by which refs.RemovedBlockNode, loadBlockNodes and loadAskNodes
// (refs.Node, refs.Edges, refs.TargetNames) read the first version that held a block: aliased
// alias, over block block of document artifact, both SQL expressions of the outer row. Its
// columns are version, the lowest version that recorded a text of the block; known, whether that
// version is 1 or a block-aware build indexed the version before it; and that version's authors
// and created_at. A block with no recorded text leaves each null.
func MainE4cb76f8BlockFirstVersion(alias, artifact, block string) string {
	return `left join lateral (
		select t.version,
		       t.version = 1 or exists (
		         select 1 from document_indexed_versions i where i.artifact_id = t.artifact_id and i.version = t.version - 1
		       ) as known,
		       v.authors, v.created_at
		from document_block_texts t
		left join artifact_versions v on v.artifact_id = t.artifact_id and v.number = t.version
		where t.artifact_id = ` + artifact + ` and t.block_id = ` + block + ` and t.text is not null
		order by t.version limit 1
	) ` + alias + ` on true`
}

// MainE4cb76f8RemovedBlockNode is the statement of refs.RemovedBlockNode
// (internal/dispatch/refs/blocks.go, RemovedBlockNode) at e4cb76f8, which reads
// MainE4cb76f8BlockFirstVersion for one block and nothing else of the block texts. It binds the
// document as $1, the block as $2 and the version that removed it as $3, and answers one row: the
// lateral's version, known, authors and created_at, the removing version's authors and
// created_at, and the latest version below it that a block-aware build indexed. The lateral's
// four columns are what main's loaders read of a current block too, so they are the oracle of
// the first version refs.Node answers for one.
var MainE4cb76f8RemovedBlockNode = `
		select first.version, first.known, first.authors, first.created_at, removed.authors, removed.created_at,
		       (select max(i.version) from document_indexed_versions i where i.artifact_id = b.artifact_id and i.version < $3)
		from (select $1::uuid as artifact_id, $2::text as block_id) b
		` + MainE4cb76f8BlockFirstVersion("first", "b.artifact_id", "b.block_id") + `
		left join artifact_versions removed on removed.artifact_id = b.artifact_id and removed.number = $3
	`

// MainE4cb76f8RecordedBlockTexts is the statement by which respelledBlocks
// (internal/dispatch/refs/blocks_respelled.go, which refs.BlockIndexing.KeepRespelled calls) reads
// each candidate's recorded text at the version that stored it, at e4cb76f8. It binds the document
// as $1 and, as $2 and $3, the block ids and the version of each, and answers a row for each pair
// whose version recorded a text of the block: the block id and that text. It names no version in
// its answer, so a caller that reads one block at two versions sends it once for each.
const MainE4cb76f8RecordedBlockTexts = `
		select t.block_id, t.text
		from unnest($2::text[], $3::integer[]) as c (id, version)
		join document_block_texts t on t.artifact_id = $1 and t.block_id = c.id and t.version = c.version
		where t.text is not null
	`

// mainE4cb76f8DocumentColumns is refs' documentColumns("a") at e4cb76f8: the columns of the
// artifacts row a a block candidate's reference is made of.
const mainE4cb76f8DocumentColumns = `a.id::text, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.kind, a.is_primary`

// MainE4cb76f8PinnedBlockAddress is the address of a pinned block's node as main's two prefix
// statements below write it for their visibility predicate: a caller that reads for a person
// passes each of them ` and ` followed by refs.VisibleKind("block", MainE4cb76f8PinnedBlockAddress,
// "$4"), and binds refs.VisibilityArg of that person as $4.
const MainE4cb76f8PinnedBlockAddress = `a.ref_key || '#' || t.block_id`

// MainE4cb76f8BlockPrefixCandidates is the statement blockPrefixCandidates
// (internal/dispatch/refs/prefix.go, which refs.ResolvePrefix calls) sends for a pinned scope at
// e4cb76f8. It binds the document's ref_key as $1, the prefix, lowercased, as $2 and the pinned
// version as $3, and answers, in block id order and at most main's ten, each block whose id starts
// with the prefix and whose latest row at or before the version holds a text, where a block-aware
// build indexed the version: the block id, that text and the document's columns. andVisible is
// what main writes after the test of the indexed version: "" for a read for no person, and
// MainE4cb76f8PinnedBlockAddress says what a reader's is.
func MainE4cb76f8BlockPrefixCandidates(andVisible string) string {
	return `select t.block_id, t.text, ` + mainE4cb76f8DocumentColumns + `
			from artifacts a
			cross join lateral (
				select distinct on (b.block_id) b.block_id, b.text
				from document_block_texts b
				where b.artifact_id = a.id and b.version <= $3 and starts_with(lower(b.block_id), $2)
				order by b.block_id, b.version desc
			) t
			where a.ref_key = $1 and t.text is not null
			  and exists (select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = $3)` +
		andVisible + `
			order by t.block_id limit 10`
}

// MainE4cb76f8BlockShortIDCandidates is the statement blockShortIDCandidates
// (internal/dispatch/refs/target_prefixes.go, which refs.ResolvePrefixes calls) sends for its
// pinned ids at e4cb76f8. It binds, as $1, $2 and $3, the ref_key of each id's document, its
// prefix, lowercased, and the version its reference pins (bigint[]), and answers for each id, by
// its ordinal from 1 and then in block id order, at most main's ten blocks as
// MainE4cb76f8BlockPrefixCandidates answers them: the ordinal, the block id, its text and the
// document's columns. andVisible is what main writes after the test of the text, as for that
// statement.
func MainE4cb76f8BlockShortIDCandidates(andVisible string) string {
	return `select p.n, t.block_id, t.text, ` + mainE4cb76f8DocumentColumns + `
			from unnest($1::text[], $2::text[], $3::bigint[]) with ordinality as p (document, prefix, pin, n)
			join artifacts a on a.ref_key = p.document
			cross join lateral (
				select t.block_id, t.text
				from (
					select distinct on (b.block_id) b.block_id, b.text
					from document_block_texts b
					where b.artifact_id = a.id and b.version <= p.pin and starts_with(lower(b.block_id), p.prefix)
					order by b.block_id, b.version desc
				) t
				where t.text is not null` +
		andVisible + `
				order by t.block_id limit 10
			) t
			where exists (select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = p.pin)
			order by p.n, t.block_id`
}

// MainE4cb76f8BlockTexts is the statement by which refs.BlockTexts
// (internal/dispatch/refs/target_texts.go, BlockTexts) reads the current texts of documents'
// blocks at e4cb76f8. It binds the blocks' node ids, '<document ref_key>#<block id>', as $1
// (text[]), and answers a row for each the index holds whose latest row holds a text: its node
// id, its document's id, its block id and that text.
const MainE4cb76f8BlockTexts = `
			select d.node_id, d.artifact_id::text, d.block_id, held.text
			from document_blocks d
			join lateral (
				select t.text from document_block_texts t
				where t.artifact_id = d.artifact_id and t.block_id = d.block_id
				order by t.version desc limit 1
			) held on true
			where d.node_id = any($1) and held.text is not null`

// MainE4cb76f8OutermostContainers is the statement of refs.OutermostContainers
// (internal/dispatch/refs/block_containers.go, OutermostContainers) at e4cb76f8. It binds, as $1
// and $2, the document id (uuid[]) and the block id (text[]) of each block asked, and answers a
// row for each distinct outermost container: the ordinals, from 1, of the blocks it holds, its
// document's id, its block id and the text of its latest row, null where that row recorded it
// deleted, which main's reader leaves out.
const MainE4cb76f8OutermostContainers = `
		with recursive chain (ordinality, artifact_id, block_id, parent_block_id, projected, depth) as (
			select asked.ordinality, d.artifact_id, d.block_id, d.parent_block_id, d.node_address is not null, 0
			from unnest($1::uuid[], $2::text[]) with ordinality as asked (artifact_id, block_id)
			join document_blocks d on d.artifact_id = asked.artifact_id and d.block_id = asked.block_id
			union all
			select chain.ordinality, d.artifact_id, d.block_id, d.parent_block_id, d.node_address is not null, chain.depth + 1
			from chain
			cross join lateral (
				select d.artifact_id, d.block_id, d.parent_block_id, d.node_address from document_blocks d
				where d.artifact_id = chain.artifact_id and d.block_id = chain.parent_block_id
				limit 1
			) d
		) cycle block_id set looped using path,
		outermost as (
			select chain.ordinality, chain.artifact_id,
			       min(chain.block_id) filter (where chain.depth > 0 and chain.parent_block_id is null) as block_id
			from chain
			group by chain.ordinality, chain.artifact_id
			having bool_and(chain.projected)
			   and bool_or(chain.depth > 0 and chain.parent_block_id is null)
		)
		select array_agg(outermost.ordinality), outermost.artifact_id::text, outermost.block_id, (
			select t.text from document_block_texts t
			where t.artifact_id = outermost.artifact_id and t.block_id = outermost.block_id
			order by t.version desc limit 1
		)
		from outermost
		group by outermost.artifact_id, outermost.block_id`

// mainE4cb76f8PartOfAsOf is partOfAsOf (internal/dispatch/refs/block_containers.go) at e4cb76f8,
// the lateral MainE4cb76f8OutermostContainerAt reads one step of its walk by, over the block node
// at address, an expression of the statement.
func mainE4cb76f8PartOfAsOf(address string) string {
	return `
				select newest.to_kind, newest.to_id from (
					select distinct on (t.kind, t.to_kind, t.to_id) t.to_kind, t.to_id, t.asserted, t.at, t.seq
					from graph_tuples t
					where t.from_kind = $4 and t.from_id = ` + address + ` and t.kind = $5 and t.at <= pinned.at
					order by t.kind, t.to_kind, t.to_id, t.at desc, t.seq desc
				) newest
				where newest.asserted
				order by newest.at desc, newest.seq desc
				limit 1
			`
}

// MainE4cb76f8OutermostContainerAt is the statement of refs.OutermostContainerAt
// (internal/dispatch/refs/block_containers.go, OutermostContainerAt) at e4cb76f8. It binds the
// document as $1, the block as $2, the version as $3, and as $4, $5 and $6 what main binds there:
// the block node kind `block` (refs.BlockNodeKind), the tuple kind `part_of`
// (graphstore.TuplePartOf) and the node kind `artifact`. It answers one row: whether the store
// states a part_of of the block at or before the version's time, and the text of the block's
// outermost container at the version, null where the walk reaches none or it has no text there.
var MainE4cb76f8OutermostContainerAt = `
		with recursive pinned as (
			select v.created_at as at, a.ref_key, a.ref_key || '#' as blocks
			from artifact_versions v
			join artifacts a on a.id = v.artifact_id
			where v.artifact_id = $1::uuid and v.number = $3
		), chain (depth, to_kind, to_id) as (
			select 1, held.to_kind, held.to_id
			from pinned
			cross join lateral (` + mainE4cb76f8PartOfAsOf(`pinned.blocks || $2`) + `) held
			union all
			select chain.depth + 1, held.to_kind, held.to_id
			from chain
			cross join pinned
			cross join lateral (` + mainE4cb76f8PartOfAsOf(`chain.to_id`) + `) held
			where chain.to_kind = $4 and starts_with(chain.to_id, pinned.blocks)
		) cycle to_id set looped using path,
		outermost as (
			select substr(chain.to_id, length(pinned.blocks) + 1) as block_id
			from chain
			cross join pinned
			where chain.to_kind = $4
			  and exists (select 1 from chain reached where reached.to_kind = $6 and reached.to_id = pinned.ref_key)
			order by chain.depth desc
			limit 1
		)
		select exists (
		           select 1 from graph_tuples t
		           where t.from_kind = $4 and t.from_id = (select blocks from pinned) || $2 and t.kind = $5
		             and t.at <= (select at from pinned)
		       ),
		       (
		           select t.text from document_block_texts t
		           where t.artifact_id = $1::uuid and t.block_id = (select block_id from outermost) and t.version <= $3
		           order by t.version desc limit 1
		       )
	`

// MainE4cb76f8BlockIndexAtTheCut is blockIndexAtTheCutStatement
// (internal/dispatch/api/document_as_of.go, which the server's versionAtTheCut sends) at
// e4cb76f8. It binds the document as $1 and answers, for the document's newest version, each
// block id with the text of its latest row at or before that version, where that row holds a text
// and a block-aware build indexed the version. Main sends it under a cut, where the newest
// version is the artifact_versions shadow's: a caller that holds a read at a cut to it sends it
// under the same cut (the store binds a statement its context carries a cut for).
const MainE4cb76f8BlockIndexAtTheCut = `
		select t.block_id, t.text
		from (select max(v.number) as number from artifact_versions v where v.artifact_id = $1) n
		cross join lateral (
			select distinct on (b.block_id) b.block_id, b.text
			from document_block_texts b
			where b.artifact_id = $1 and b.version <= n.number
			order by b.block_id, b.version desc
		) t
		where t.text is not null
		  and exists (select 1 from document_indexed_versions i where i.artifact_id = $1 and i.version = n.number)`

// MainE4cb76f8CoveredBlockKind and MainE4cb76f8CoveredBlockAddress are the node kind and the
// address of a covered block as main's search statements write them for the visibility predicate
// of MainE4cb76f8SearchCoveredBlock: a caller that reads for a person passes that statement
// refs.VisibleEnd(refs.AnyKind, MainE4cb76f8CoveredBlockKind, MainE4cb76f8CoveredBlockAddress, true,
// "$6"), whose AnyKind tests a node of a standing kind for stale as main's predicate tested every
// end, and binds refs.VisibilityArg of that person as $6.
const (
	MainE4cb76f8CoveredBlockKind    = `case r.kind when 'document' then 'block' else r.kind || '_block' end`
	MainE4cb76f8CoveredBlockAddress = `case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id`
)

// MainE4cb76f8SearchCoveredBlock is the lateral by which every search statement picks the block of
// a hit's window that matched (internal/dispatch/api/search.go, searchPageAndTailReading, its join
// `hit`) at e4cb76f8, run alone over one hit. Main's statements read it over the page's row r, the
// row's document ar and the query q; here r is what the caller binds - the hit's kind as $1
// (`document`, `comment`, `ask` or `message`), its document's id as $2 (uuid, null for none), its
// id as $3 and the block ids its window covers as $4 (text[]) - ar the artifacts row of $2, and q
// the words bound as $5, read as main's opener reads a query that took no fallback
// (websearch_to_tsquery). It answers one row: the covered block main picks, the one whose text
// ranks highest for the query and the earliest in the window among equals, null where the window
// covers none. visible is the predicate main writes in the lateral's where: `true` for none, and
// MainE4cb76f8CoveredBlockKind says what a reader's is.
func MainE4cb76f8SearchCoveredBlock(visible string) string {
	return `
select hit.block_id
  from (select $1::text as kind, $2::uuid as artifact_id, $3::text as id, $4::text[] as covers) r
  left join artifacts ar on ar.id = r.artifact_id
  cross join (select websearch_to_tsquery('english', $5::text) as tsq) q
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_texts x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select x.text from comment_block_texts x
                                 where x.comment_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'ask' then (select x.text from ask_block_texts x
                                 where x.ask_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'message' then (select x.excerpt from message_blocks x
                                 where x.message_id = r.id::uuid and x.block_id = covered.block_id)
        end as text
      ) block
     where ` + visible + `
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
`
}

// MainE4cb76f8SizedTexts is the sized_texts arm of the graph census's sizing
// (internal/dispatch/graphcensus/sizing_kinds.go, sizingWritesWith) at e4cb76f8, with the four
// counts main's storeKinds reads over it, in their order: `block`, a text with no row of the block
// before it; `block_restored`, a text after a row that recorded the block deleted; `block_gone`, a
// row that recorded the block deleted; and `block_text`, every row with a text. It binds nothing,
// and its window is main's, the versions written in the 28 days before the statement runs.
const MainE4cb76f8SizedTexts = `
	with sized_texts as (
		select t.text is not null as written, earlier.held as earlier
		from artifact_versions v
		join document_block_texts t on t.artifact_id = v.artifact_id and t.version = v.number
		left join lateral (
			select p.text is not null as held from document_block_texts p
			where p.artifact_id = t.artifact_id and p.block_id = t.block_id and p.version < t.version
			order by p.version desc limit 1
		) earlier on true
		where v.created_at > now() - interval '28 days'
	)
	select (select count(*) from sized_texts where written and earlier is null),
	       (select count(*) from sized_texts where written and not earlier),
	       (select count(*) from sized_texts where not written),
	       (select count(*) from sized_texts where written)`

// MainE4cb76f8ReplayVersions is replayVersionsQuery
// (internal/dispatch/graphcensus/sizing_replay.go, which replayParents reads) at e4cb76f8, with
// main's window of 28 days written in. It binds nothing and answers, in document and version
// order, a version's texts before the version itself: for each indexed version written inside the
// window and the indexed version before the first of them, a row of part 1 with the document's id,
// the version, its document's ref_key and its markdown; and, ahead of each version inside the
// window, a row of part 0 for each block text it recorded, with the block id, the text and the
// text the block's row before it held. Each row is (document id, version, part, ref_key, markdown,
// block id, text, earlier text), a part's other columns null. It reads the markdown through the
// version accessor (versions.TextOf), which answers a whole row's markdown as main's column read
// did, since no non-test reader outside that package may name the column.
var MainE4cb76f8ReplayVersions = `
	with indexed as (
		select i.artifact_id, i.version, v.created_at > now() - interval '28 days' as inside,
		       coalesce(lead(v.created_at > now() - interval '28 days')
		                over (partition by i.artifact_id order by i.version), false) as followed_inside
		from document_indexed_versions i
		join artifact_versions v on v.artifact_id = i.artifact_id and v.number = i.version
	),
	replayed as (select artifact_id, version, inside from indexed where inside or followed_inside)
	select r.artifact_id::text, r.version, 1, a.ref_key, ` + versions.TextOf("v") + `, null::text, null::text, null::text
	from replayed r
	join artifact_versions v on v.artifact_id = r.artifact_id and v.number = r.version
	join artifacts a on a.id = r.artifact_id
	union all
	select r.artifact_id::text, r.version, 0, null, null, t.block_id, t.text, earlier.text
	from replayed r
	join document_block_texts t on t.artifact_id = r.artifact_id and t.version = r.version
	left join lateral (
		select p.text from document_block_texts p
		where p.artifact_id = t.artifact_id and p.block_id = t.block_id and p.version < t.version
		order by p.version desc limit 1
	) earlier on true
	where r.inside
	order by 1, 2, 3, 6`
