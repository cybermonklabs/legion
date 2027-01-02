package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const resolveLogin = "login"

const (
	drawListedSessions mixQueryDraw = "{listed_sessions}"
	drawSessionChunk   mixQueryDraw = "{session_chunk}"
	drawItems          mixQueryDraw = "{items}"
	drawBaseBranch     mixQueryDraw = "{base_branch}"
	drawApprovedHead   mixQueryDraw = "{approved_head}"
	drawNewHead        mixQueryDraw = "{new_head}"
)

const (
	mixListedSessionsStream    = 0x6c6973746564
	mixAgentStateRowBytes      = 400
	mixReferenceReadQueryChars = 12000
	mixReferenceReadPages      = 2000
	mixSearchRecordDays        = 7
)

type mixReadItems struct {
	itemQueries   map[string][]string
	forwardMerges []mixForwardMerge
	commenters    []string
}

type mixForwardMerge struct{ repo, base, approved, head string }

var mixDryForwardMerge = mixForwardMerge{repo: "owner-1/repo-1", base: "main", approved: strings.Repeat("a", 40), head: strings.Repeat("b", 40)}

type mixItemRead struct {
	names string
	dry   url.Values
	load  func(context.Context, *pgx.Conn, *mixSetup) ([]string, error)
}

var mixItemReads = map[string]*mixItemRead{
	"GET /api/v1/block-links":     mixBlockLinkRead,
	"GET /api/v2/block-links":     mixBlockLinkRead,
	"GET /api/v1/reference-reads": mixReferenceReadsRead,
	"GET /api/v2/reference-reads": mixReferenceReadsRead,
	"GET /api/v1/search-records":  mixSearchRecordsRead(100, nil),
	"GET /api/v2/search-records":  mixSearchRecordsRead(500, url.Values{"limit": {"500"}}),
}

var mixBlockLinkRead = &mixItemRead{
	names: "two documents, a block of one citing a block of the other",
	dry:   url.Values{"from": {"dispatch://DRY-1/spec"}, "to": {"dispatch://DRY-2/spec"}},
	load:  loadMixBlockLinks,
}

var mixReferenceReadsRead = &mixItemRead{
	names: "the items an issue's texts cite",
	dry:   url.Values{"read": {"/api/v1/issues/DRY-1/summary", "/api/v1/issues/DRY-2/summary"}},
	load:  loadMixReferenceReads,
}

func mixSearchRecordsRead(size int, page url.Values) *mixItemRead {
	return &mixItemRead{
		names: "a day of search records",
		dry:   url.Values{"from": {"2026-01-01T00:00:00Z"}, "to": {"2026-01-02T00:00:00Z"}},
		load: func(ctx context.Context, conn *pgx.Conn, _ *mixSetup) ([]string, error) {
			return loadMixSearchPages(ctx, conn, size, page)
		},
	}
}

func mixItemReadsOf(p *mixPools, s *mixSetup) []mixListRead {
	p.itemQueries = map[string][]string{}
	var reads []mixListRead
	mountsOf := map[*mixItemRead][]string{}
	for _, e := range s.entries {
		mount := e.Method + " " + e.Route
		read := mixItemReads[mount]
		if read == nil {
			continue
		}
		mountsOf[read] = append(mountsOf[read], mount)
		if len(mountsOf[read]) > 1 {
			continue
		}
		name := "the queries of " + mount
		reads = append(reads, mixListRead{name, func(ctx context.Context, conn *pgx.Conn) (func(), error) {
			done := s.listing(name)
			queries, err := read.load(ctx, conn, s)
			if err != nil {
				return nil, fmt.Errorf("%s for %s: %w", read.names, mount, err)
			}
			done(len(queries))
			return func() {
				for _, mount := range mountsOf[read] {
					p.itemQueries[mount] = queries
				}
			}, nil
		}})
	}
	if slices.ContainsFunc(s.entries, func(e *mixEntry) bool { return entryCorrelationOf(e.Method, e.Route) == correlateForwardMerge }) {
		reads = append(reads, mixListRead{"the forward merges", func(ctx context.Context, conn *pgx.Conn) (_ func(), err error) {
			done := s.listing("the forward merges")
			if p.forwardMerges, err = loadMixForwardMerges(ctx, conn); err != nil {
				return nil, fmt.Errorf("the approved and later heads of pull requests: %w", err)
			}
			done(len(p.forwardMerges))
			return nil, nil
		}})
	}
	if slices.ContainsFunc(s.entries, namesALogin) {
		reads = append(reads, mixListRead{"the people with a comment", func(ctx context.Context, conn *pgx.Conn) (_ func(), err error) {
			done := s.listing("the people with a comment")
			if p.commenters, err = loadMixCommenters(ctx, conn, s); err != nil {
				return nil, fmt.Errorf("the people with a comment: %w", err)
			}
			done(len(p.commenters))
			return nil, nil
		}})
	}
	return reads
}

func namesALogin(e *mixEntry) bool { return slices.Contains(routeHoles(e.Route), "login") }

func (p *mixPools) readItemGaps(e *mixEntry, correlation mixCorrelation) []string {
	var why []string
	mount := e.Method + " " + e.Route
	if read, ok := mixItemReads[mount]; ok && len(p.itemQueries[mount]) == 0 {
		why = append(why, fmt.Sprintf("its query names %s, and the copy holds none", read.names))
	}
	if correlation == correlateForwardMerge && len(p.forwardMerges) == 0 {
		why = append(why, "its query names a pull request's approved head and a later head, and the copy holds no pull request with both")
	}
	if namesALogin(e) && len(p.commenters) == 0 {
		why = append(why, "its {login} names a person with a comment, and the copy holds none")
	}
	return why
}

func (h *mixHoleDraw) mapLogins(s *mixSetup) {
	people := s.pools.commenters
	if s.pools.dry {
		people = s.pools.people
	}
	if h.resolver != resolveLogin || len(people) == 0 {
		return
	}
	for i := range h.top {
		h.top[i] = people[i%len(people)]
	}
	h.rest = people[min(len(h.top), len(people)-1):]
}

func (d *mixDrawer) listedSessions(e *mixEntry, reader string) string {
	ids := d.s.registeredIDs(d.ids)
	if len(ids) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(reader))
	page := rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), mixListedSessionsStream))
	n := min(max(answerSize(e, page)/mixAgentStateRowBytes, 1), len(ids), contracts.KnownSessionsMax)
	start := page.IntN(len(ids))
	names := url.Values{}
	for i := range n {
		names.Add("id", ids[(start+i)%len(ids)])
	}
	return names.Encode()
}

func (d *mixDrawer) sessionChunk(r *rand.Rand) string {
	ids := slices.Sorted(slices.Values(d.s.registeredIDs(d.ids)))
	if len(ids) == 0 {
		return ""
	}
	chunks := slices.Collect(slices.Chunk(ids, contracts.KnownSessionsMax))
	return url.Values{"id": chunks[r.IntN(len(chunks))]}.Encode()
}

func (s *mixSetup) itemQuery(r *rand.Rand, e *mixEntry) string {
	mount := e.Method + " " + e.Route
	if s.pools.dry {
		return mixItemReads[mount].dry.Encode()
	}
	queries := s.pools.itemQueries[mount]
	if len(queries) == 0 {
		return ""
	}
	return queries[r.IntN(len(queries))]
}

func (s *mixSetup) drawForwardMerge(r *rand.Rand) (vals, srcs map[string]string) {
	m := mixDryForwardMerge
	if !s.pools.dry {
		if len(s.pools.forwardMerges) == 0 {
			return nil, nil
		}
		m = s.pools.forwardMerges[r.IntN(len(s.pools.forwardMerges))]
	}
	owner, repo, _ := strings.Cut(m.repo, "/")
	return map[string]string{"owner": owner, "repo": repo, string(drawBaseBranch): m.base, string(drawApprovedHead): m.approved, string(drawNewHead): m.head},
		map[string]string{"owner": owner, "repo": repo}
}

func mixVisibleDocument(alias string) string {
	return liveDocumentSQL(alias) + ` and ` + alias + `.session_id is null and ` + alias + `.project_key in ` + mixReadable +
		` and ` + outsideProbeProjects(alias+".project_key")
}

func mixDocumentAddress(alias string) string {
	return `'dispatch://' || coalesce(` + alias + `.issue_key, ` + alias + `.project_key) || case
		when ` + alias + `.issue_key is not null and ` + alias + `.slug = 'spec' then '/spec' else '/artifact/' || ` + alias + `.slug end`
}

func loadMixBlockLinks(ctx context.Context, conn *pgx.Conn, s *mixSetup) ([]string, error) {
	pairs, err := loadMixPairs(ctx, conn, s.listText.of(`with links as materialized (
		select distinct r.artifact_id as source, t.artifact_id as target from public.block_refs r
		join public.document_blocks f on f.artifact_id = r.artifact_id and f.block_id = r.block_id
		join public.document_blocks t on t.node_id = r.to_id
		where r.to_kind = 'block'
	)
	select `+mixDocumentAddress("a")+`, `+mixDocumentAddress("b")+` from links`+
		mixLookUp("artifacts", "a", `a.id = links.source and `+mixVisibleDocument("a"))+
		mixLookUp("artifacts", "b", `b.id = links.target and `+mixVisibleDocument("b"))+`
	order by md5(a.id::text || b.id::text) limit $1`))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, pair := range pairs {
		out = append(out, url.Values{"from": {pair[0]}, "to": {pair[1]}}.Encode())
	}
	return out, nil
}

func mixVisibleSearchRecord(alias string) string {
	kept := `coalesce(` + alias + `.filters->'projects', '[]'::jsonb)`
	return `not ` + alias + `.filters ? 'number_project' and ` + alias + `.shape <> 'issue-key'
		and coalesce((` + alias + `.filters->>'project_count')::int, 0) <= jsonb_array_length(` + kept + `)
		and (jsonb_array_length(` + kept + `) > 0 or not ` + access.ViewerFlag(mixSharedTokenViewer, "private") + `)
		and not exists (select from jsonb_array_elements_text(` + kept + `) as named (key)
			where not ` + access.ProjectClause("named.key", mixSharedTokenViewer) + `)`
}

func loadMixSearchPages(ctx context.Context, conn *pgx.Conn, size int, page url.Values) ([]string, error) {
	rows, err := conn.Query(ctx, `with newest as materialized (
		select r.searched_at, r.id from public.search_records r
		where r.caller_kind in ('user', 'token') and `+mixVisibleSearchRecord("r")+`
		order by r.searched_at desc, r.id desc limit 1
	), held as (
		select r.searched_at at time zone 'utc' as moment, r.id::text as id, date_trunc('day', r.searched_at at time zone 'utc') as day,
			row_number() over (partition by date_trunc('day', r.searched_at at time zone 'utc') order by r.searched_at, r.id) as place
		from public.search_records r cross join newest
		where r.searched_at >= (date_trunc('day', newest.searched_at at time zone 'utc') - make_interval(days => $2 - 1)) at time zone 'utc'
			and (r.searched_at, r.id) <= (newest.searched_at, newest.id) and `+mixVisibleSearchRecord("r")+`
	), pages as (
		select day, '' as after, 0::bigint as place from held where place = 1
		union all
		select day, to_char(moment, 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') || ',' || id, place from held where place % $1 = 0
	)
	select to_char(day, 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), to_char(day + interval '1 day', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), after
	from pages order by day, place`, size, mixSearchRecordDays)
	if err != nil {
		return nil, err
	}
	var from, to, after string
	var out []string
	_, err = pgx.ForEachRow(rows, []any{&from, &to, &after}, func() error {
		query := url.Values{"from": {from}, "to": {to}}
		for name, values := range page {
			query[name] = values
		}
		if after != "" {
			query.Set("after", after)
		}
		out = append(out, query.Encode())
		return nil
	})
	return out, err
}

func (s *mixSetup) readIssueKeys() []string {
	if s.seeded() || s.issueRead == nil {
		return nil
	}
	var keys []string
	for _, source := range slices.Concat(s.issueRead.top, s.issueRead.rest) {
		project, number, err := splitIssueKey(source)
		if err != nil || number > s.spans[project] {
			continue
		}
		for replica := range max(1, s.copy.Multiple) {
			keys = append(keys, project+"-"+strconv.Itoa(number+replica*s.spans[project]))
		}
	}
	return keys
}

func loadMixReferenceReads(ctx context.Context, conn *pgx.Conn, s *mixSetup) ([]string, error) {
	rows, err := conn.Query(ctx, s.listText.of(`with page as materialized (
		select i.key from public.issues i
		where (coalesce(cardinality($1::text[]), 0) = 0 or i.key = any($1)) and `+mixSharedTokenIssue+`
		order by md5(i.key) limit $2
	), source as materialized (
		select page.key as page, 'artifact' as kind, a.id::text as id from page`+
		mixLookUp("artifacts", "a", `a.issue_key = page.key and `+mixVisibleDocument("a"))+`
		union all select page.key, 'comment', c.id::text from page join public.comments c on c.issue_key = page.key where c.deleted_at is null
		union all select page.key, 'ask', k.id::text from page join public.asks k on k.issue_key = page.key
		union all select page.key, 'message', m.id::text from page join public.messages m on m.issue_key = page.key where m.deleted_at is null
	), target as materialized (
		select distinct source.page, r.to_kind, r.to_id from source
		join public.refs r on r.from_kind = source.kind and r.from_id = source.id
	), read as (
		select target.page, 'issue' as kind, i.key as owner, '' as id from target`+
		mixLookUp("issues", "i", `target.to_kind = 'issue' and i.key = target.to_id and `+mixSharedTokenIssue)+`
		union all
		select target.page, case when a.issue_key is null then 'document' else 'issue' end, coalesce(a.issue_key, a.project_key),
			case when a.issue_key is null then a.slug else '' end from target`+
		mixLookUp("artifacts", "a", `target.to_kind = 'artifact' and a.ref_key = target.to_id and `+mixVisibleDocument("a"))+`
		union all
		select target.page, 'block', `+mixDocumentAddress("a")+`, b.block_id from target`+
		mixLookUp("document_blocks", "b", `target.to_kind = 'block' and b.node_id = target.to_id`)+
		mixLookUp("artifacts", "a", `a.id = b.artifact_id and `+mixVisibleDocument("a"))+`
		union all
		select target.page, 'comment', '', c.id::text from target`+
		mixLookUp("comments", "c", `target.to_kind = 'comment' and c.id = `+store.CastableUUID("target.to_id")+` and c.deleted_at is null and `+mixSharedTokenComment)+`
		union all
		select target.page, 'ask', '', k.id::text from target`+
		mixLookUp("asks", "k", `target.to_kind = 'ask' and k.id = `+store.CastableUUID("target.to_id")+` and `+mixSharedTokenAsk)+`
		union all
		select target.page, 'message', m.issue_key, m.id::text from target`+
		mixLookUp("messages", "m", `target.to_kind = 'message' and m.id = `+store.CastableUUID("target.to_id")+` and m.deleted_at is null`)+
		mixLookUp("issues", "i", `i.key = m.issue_key and `+mixSharedTokenIssue)+`
	)
	select distinct page, kind, owner, id from read order by page, kind, owner, id`), s.readIssueKeys(), mixReferenceReadPages)
	if err != nil {
		return nil, err
	}
	var out, reads []string
	var page, kind, owner, id, open string
	_, err = pgx.ForEachRow(rows, []any{&page, &kind, &owner, &id}, func() error {
		if page != open {
			out = append(out, mixReadBatches(reads)...)
			open, reads = page, nil
		}
		reads = append(reads, mixReferenceRead(kind, owner, id))
		return nil
	})
	return append(out, mixReadBatches(reads)...), err
}

func mixReferenceRead(kind, owner, id string) string {
	switch kind {
	case "issue":
		return "/api/v1/issues/" + owner + "/summary"
	case "document":
		return "/api/v1/projects/" + owner + "/artifacts/" + url.PathEscape(id) + "/summary"
	case "block":
		return "/api/v1/references?" + url.Values{"to": {owner + "#b-" + text.EncodeBlockID(id)}, "view": {"node"}}.Encode()
	case "message":
		return "/api/v1/issues/" + owner + "/messages/" + id
	}
	return "/api/v1/" + kind + "s/" + id
}

func mixReadBatches(reads []string) []string {
	var batches, batch []string
	written := 0
	for _, read := range reads {
		named := url.Values{"read": {read}}.Encode()
		if len(batch) == contracts.ReferenceTargetsMax || len(batch) > 0 && written+1+len(named) > mixReferenceReadQueryChars {
			batches = append(batches, strings.Join(batch, "&"))
			batch, written = nil, 0
		}
		if len(batch) > 0 {
			written++
		}
		batch = append(batch, named)
		written += len(named)
	}
	if len(batch) > 0 {
		batches = append(batches, strings.Join(batch, "&"))
	}
	return batches
}

func loadMixForwardMerges(ctx context.Context, conn *pgx.Conn) ([]mixForwardMerge, error) {
	rows, err := conn.Query(ctx, `select h.repo, h.base_ref, r.commit_sha, h.head_sha from public.pull_request_reviews r
		join public.pull_request_heads h on h.repo = r.repo and h.number = r.number
		where r.state in ('APPROVED', 'DISMISSED') and r.commit_sha <> h.head_sha and h.base_ref <> ''
			and r.commit_sha ~ '^[0-9a-f]{40}$' and h.head_sha ~ '^[0-9a-f]{40}$' and h.repo ~ '^[^/]+/[^/]+$'
		order by md5(h.repo || h.number::text || r.reviewer) limit $1`, mixDocPairLimit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (m mixForwardMerge, err error) {
		return m, row.Scan(&m.repo, &m.base, &m.approved, &m.head)
	})
}

func loadMixCommenters(ctx context.Context, conn *pgx.Conn, s *mixSetup) ([]string, error) {
	rows, err := conn.Query(ctx, s.listText.of(`select t.to_id from public.graph_tuples t
		join public.graph_nodes p on p.kind = t.to_kind and p.id = t.to_id and p.state <> '`+graphstore.StateGone+`'
		join public.comments c on c.id = `+store.CastableUUID("t.from_id")+`
		where t.from_kind = '`+graphstore.KindComment+`' and t.kind = '`+graphstore.TupleAuthoredBy+`' and t.to_kind = '`+graphstore.KindPerson+`'
			and t.asserted and c.deleted_at is null and `+mixSharedTokenComment+`
		group by t.to_id order by count(*) desc, t.to_id limit $1`), mixPoolLimit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
