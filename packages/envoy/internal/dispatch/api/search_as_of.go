package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A search at a past time, the cut (decision 8 of INFRA-4620's plan), runs statements of its own.
// Leg builders of their own make them (searchAsOfKeywordLegs, searchAsOfMeaningBody), beside the
// present ones, so no statement of the related-item check changes (related_statements.go). They
// run under the cut, so the store binds them (asof.Bind): a table that a statement names bare is
// its shadow at the cut, and a table that it names with its schema is the present table.
//
//   - The keyword arms of issues, comments, messages and asks read the keyword table at the cut
//     (store.TextVersions, the CTE text_versions) in place of the items' search columns. Each arm
//     matches and ranks the version of the item that held at the cut: it matches through the
//     table's GIN index on the vector each row stores (match_search) with the query's words alone,
//     and keeps and ranks the versions whose whole vector (search) the query matches
//     (searchAsOfVersions), since an issue version that the keyword fill's background pass
//     narrowed stores its spec's lexemes without positions. The relation puts a whole vector
//     together once for each version at the cut that text_matched reads - each version of the
//     search's kinds that the index matched, or each version of those kinds where the query has no
//     part the index can answer - and the test of the whole query and the rank read that one value.
//     A comment or a message that has a present deleted_at gives no hit (decision 14).
//   - The keyword arms of comments, asks and messages read each post's issue at the cut once for
//     all its matched posts, and a post's own columns from its present row; a column a write
//     changes they read from the shadow only where a filter or the page needs it
//     (searchAsOfPosts, searchAsOfShown). A search that narrows by no status, author or time and
//     whose query has a word to rank by reads the issue and the present row only of the posts that
//     can take one of their kind's places, ranked by the keyword table's columns first
//     (searchAsOfBoundedPosts).
//   - The document arm reads each document's newest version at the cut (searchAsOfDocumentLegs).
//   - The issue arms read the issues shadow, and every row filter reads the state at the cut.
//   - A meaning arm walks its windows nearest first and keeps a window only when its item did not
//     change after the cut, and only a window embedded at or before the cut (searchAsOfMeaningBody).
//     A search of one project walks that project's windows alone once the embeddings project_key
//     fill is done (searchAsOfMeaningScopedQuery), and its ask and message arms test that
//     project's posts alone (searchAsOfAsksOfProject, searchAsOfMessagesOfProject). Posts use
//     their immutable present columns; mutable filter columns and the fields a hit shows come from
//     the shadows when needed. Issues use their present rows where unchanged at the cut
//     (searchAsOfRowThen), and documents use the artifacts shadow. Each window carries what the
//     arm projects of it. Every arm but the issue arm reads the issue of the windows it keeps as
//     it stood at the cut after its walk, once for each distinct issue (searchAsOfKeptIssues), and
//     the comment and document arms read the projects at the cut once for the statement
//     (searchAsOfProjects). The ask and message arms test, for each window the walk tests, whether
//     its post's issue exists at the cut, before the limit (searchAsOfPostWindows): the message
//     arm drops a window whose issue does not, and the ask arm takes such an ask's project from
//     its document.
//   - Each hit's snippet comes from the text of its item at the cut (searchAsOfTexts).
//
// A search at a cut does not broaden (D2): search_term_stats counts the present text only.

// searchAsOfVersions is the members of a past-time statement's WITH list after q, for a search
// that ranks each post kind's matches first (ranksFirst: one that narrows by no status, author or
// time, and whose query has a word to rank by; searchParameters.ranksFirstAtACut) or for one that
// reads them whole:
//
//   - text_versions, the keyword table at the cut. It is NOT MATERIALIZED, so that each read of
//     it reaches the table's indexes. The arm of the issues the query names by key, the meaning
//     arms and the snippets read it.
//   - text_matched, its versions that the query matches, which the keyword arms read. It is
//     MATERIALIZED: it reads the table's GIN index once, by the words alone, unless the query's
//     querytree is T. The index holds each row's stored vector, match_search, which for an issue
//     version that the keyword fill's background pass narrowed holds its spec's lexemes without
//     positions; the words alone are lexemes, & and | (below), which such a vector answers as its
//     whole vector does, since the two hold the same lexemes. It tests the whole query, and ranks
//     each match, on the version's whole vector, search, which the relation puts together for a
//     narrowed row from the row and its spec version's vector (store.TextVersions), once for each
//     version at the cut that a select of it reads: each version of the search's kinds that the
//     index matched in the first, and each version of those kinds in the second (below). As one
//     relation joined by each arm, the planner took the table's versions at the cut as the outer
//     side, for an estimate of a few dozen rows (it cannot read how many versions a later version
//     ends), joined each version to its item's shadow, and tested the match last: on a copy of
//     production's event log, every comment of a cut, and more than two minutes for a search at
//     the newest cut. It carries each match's rank (searchKeywordRank) in place of its vector, so
//     its rows are small, and not the relation's deleted_at, which the relation reads from the
//     post's present row by its primary key: text_standing reads the index of the deleted posts
//     when ranksFirst, and text_posts reads that column from the row itself when not. When
//     ranksFirst, it carries the version's project_key too, which text_standing narrows by.
//   - The matched posts at the cut: the bounded pipeline when ranksFirst (searchAsOfBoundedPosts,
//     whose text_bounds binds the acting credential at seen), or text_posts when not
//     (searchAsOfPosts).
//   - text_issues, the issues of text_posts at the cut (searchAsOfIssues).
//
// text_matched reads the GIN index by the query's words alone, unless the query's querytree is T,
// and tests the whole query on the versions at the cut alone. The table holds every version of
// every item, and its GIN index cannot answer a phrase (<-> or <N>) by itself: a read of it by the
// whole query would test the vector of each version the index gives, a long text's stored out of
// line, before it could leave out the versions not at the cut, and so read the vector of every
// version that holds the words, whenever it started and whatever later version replaced it. The
// words alone (searchAsOfQueryWords) are the query's querytree, which leaves out each negated
// part, with each phrase operator made &: lexemes, & and | alone, which the index answers with no
// vector read. The first select's subquery keeps of the versions the index gives those at the cut
// (text_versions' started_at test and its test for a later version) of the kinds the search asks
// for; OFFSET 0 keeps it a subquery of its own, so no test of the select over it is pushed into
// it. That select tests the whole query on those versions alone and ranks them.
//
// The answer is the whole query's over the versions at the cut, since the words alone match every
// version the whole query matches. querytree reads a negated part as true, so it drops it from an
// & or a phrase and makes an | with a negated operand true, and it keeps every other operand; a
// phrase matches only where both its operands match, so & is wider; and | stays |. The rewrite
// replaces a < and a > with digits or a - between, so it cannot touch a lexeme, which a tsquery's
// text quotes: q reads every query with websearch_to_tsquery (searchQOpener), whose lexemes come
// from the default parser's tokens that the english configuration maps to a dictionary - words of
// letters and digits, hyphenated words, numbers, versions, hosts, emails, URLs and file paths -
// none of which holds < or >. The parser reads either as a space, as the end of a URL, or as part
// of an XML tag, a token english maps to no dictionary. A query of stop words alone is empty, as
// its querytree is, and matches nothing either way.
//
// A query whose querytree is T - every part of it negated (-word), or an | with a negated
// operand - has no part the index can answer, and T cast to tsquery is the lexeme T. The second
// select reads such a query: its subquery reads the versions at the cut of the kinds the search
// asks for, each with its whole vector, and the select over it tests the whole query on that
// vector and ranks each match on it. The subquery ends in OFFSET 0, as the first select's does,
// so the planner does not flatten the relation into the select: the relation puts each version's
// whole vector together once, in the subquery, and the test and the rank both read that one
// value. Flattened, the select would copy the relation's search expression into the test and the
// rank, and so read twice, for each issue version at the cut that the query matches, its mark and,
// for a narrowed one, its spec version's vector. Each select is gated by the query's querytree
// (searchAsOfQueryTree), a scalar subquery of q that PostgreSQL computes once and tests as a
// one-time filter, so the select that does not apply reads nothing and casts nothing.
func searchAsOfVersions(versions store.TextVersions, ranksFirst bool, seen int, kinds searchKinds) string {
	columns, posts := "v.kind, v.id, ", searchAsOfPosts
	if ranksFirst {
		columns, posts = "v.kind, v.id, v.project_key, ", searchAsOfBoundedPosts(seen)
	}
	onlyKinds := ""
	if exclude := kinds.exclusionOn("v.kind"); exclude != "" {
		onlyKinds = " and not (" + exclude + ")"
	}
	matched := "select " + columns + searchKeywordRank("v.search") + " as r"
	return "text_versions as not materialized " + versions.SQL() + ",\n" +
		"text_matched as materialized (\n" +
		"  " + matched + "\n" +
		"    from (select " + columns + "v.search from text_versions v, q\n" +
		"           where " + searchAsOfQueryTree + " <> 'T' and v.match_search @@ " + searchAsOfQueryWords + onlyKinds + "\n" +
		"          offset 0) v, q\n" +
		"   where v.search @@ q.tsq\n" +
		"  union all\n" +
		"  " + matched + "\n" +
		"    from (select " + columns + "v.search from text_versions v, q\n" +
		"           where " + searchAsOfQueryTree + " = 'T'" + onlyKinds + "\n" +
		"          offset 0) v, q\n" +
		"   where v.search @@ q.tsq\n" +
		"),\n" + posts + searchAsOfIssues
}

// searchAsOfQueryTree is querytree of the query of q, as a scalar subquery of q: the query with
// each negated part read as true, and T where that leaves no part an index can answer
// (searchAsOfVersions).
const searchAsOfQueryTree = `(select querytree(q.tsq) from q)`

// searchAsOfQueryWords is the query's words alone: its querytree with each phrase operator, <-> or
// <N>, made & (searchAsOfVersions says why it matches every version the query matches). It is no
// query where querytree is T, which text_matched never casts.
const searchAsOfQueryWords = `regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery`

// searchAsOfPosts is text_posts for a search that reads each post kind's matches whole: one that
// narrows by a status, an author or a time, or whose query has no word to rank by
// (searchParameters.ranksFirstAtACut). The keyword arms of comments, asks and messages read it
// with text_issues (searchAsOfIssues) in place of the shadows of their items and of the items'
// issues (searchAsOfPostArms).
//
// text_posts is each matched version of a comment, an ask or a message, with the post's columns
// that no write changes after its insert - id, issue_key, artifact_id, author and created_at, as
// asof's commentsShadow, asksShadow and messagesShadow name them - read from its present row
// (public.comments, public.asks, public.messages) by its primary key, and a comment or a message
// whose present row has a deleted_at left out (decision 14; the relation's own deleted_at is that
// column of that row). The version at the cut proves the post was there at the cut: a post's
// first version starts at the event that made it, and a version holds at the cut only once it has
// started. So the present row stands for the shadow's in every column the arms rank and filter by.
// Every row is read: a filter may leave out any of them, and a query with no word to rank by
// ranks every row 0, so no bound on the rank can leave one out. A row a filter leaves out must
// take no place in its kind's ranking.
//
// Measured on a copy of production's event log, the keyword-only statement for `issue` at the
// copy's newest event (2026-11-24T13:41:25.812227Z): 55,084 versions match, 38,588 of them
// comments, 13,376 messages, 2,644 asks and 476 issues, and the 55,326 posts belong to 8,695
// issues. With each match joined to its post's shadow and its issue's, the comments shadow probed
// events_comment_state 38,588 times (7.0 s on a first run, 0.5 s on a second) and the issues
// shadow read events_issue_state and events_issue_activity 38,381 times for the comments alone
// (about 3.8 s and 1.5 s), and the statement took 31.1 s and 7.7 s. Read here, the issues shadow
// is read for 8,695 issues, and a post's shadow only where a filter or the page needs a column a
// write changes: its edited_at inside the updated_since filter (searchAsOfEditedAt), an ask's
// typed block inside the project filter when its issue does not decide it (searchAsOfAskProject),
// and the columns a hit shows (searchAsOfShown). The same EXPLAIN (ANALYZE, BUFFERS), run twice
// back to back on that copy before and after this change, where the second run of the old
// statement still read 215,231 blocks from outside shared_buffers: 37.3 s and 31.2 s before,
// 20.3 s and 3.3 s after. Of the 20.3 s, text_matched took 7.3 s, text_posts 6.5 s and
// text_issues 4.8 s; of the 3.3 s, 0.8 s, 0.9 s and 0.4 s.
var searchAsOfPosts = `text_posts as materialized (
  select 'comment' as kind, c.id, c.issue_key, c.artifact_id, c.author, c.created_at, v.r
    from text_matched v join public.comments c on c.id = ` + store.CanonicalUUID(`v.id`) + `
   where v.kind = 'comment' and c.deleted_at is null
  union all
  select 'ask', k.id, k.issue_key, k.artifact_id, k.author, k.created_at, v.r
    from text_matched v join public.asks k on k.id = ` + store.CanonicalUUID(`v.id`) + `
   where v.kind = 'ask'
  union all
  select 'message', m.id, m.issue_key, null::uuid, m.author, m.created_at, v.r
    from text_matched v join public.messages m on m.id = ` + store.CanonicalUUID(`v.id`) + `
   where v.kind = 'message' and m.deleted_at is null
),
`

// searchAsOfBoundedPosts is the post CTEs for a search that ranks each post kind first
// (searchParameters.ranksFirstAtACut): one that narrows by no status, author or time and whose
// query has a word to rank by. It reads a post's present row and its issue at the cut only for the
// posts that can take one of their kind's places. ranked orders each kind's rows by own, r,
// updated_at and id, and only its first $7 (contracts.SearchKindDepth) reach legs
// (searchQueryBodyReading, searchMeaningRankedPage, where the keyword rows of a kind are a list of
// their own). Every comment, ask and message row has own false, and updated_at, which the issue at
// the cut gives, orders only rows of equal r. So a row whose r is below the r of its kind's $7-th
// row by r takes no place, whatever its updated_at, and each kind's rows are ranked by r first,
// from columns the keyword table holds:
//
//   - text_standing is each matched version of a comment, an ask or a message that the project
//     filter keeps, by the version's own project_key, and that names no post a delete has marked,
//     an anti-join on the index of the deleted posts (migrations 20261124162630_comments_deleted
//     and 20261124162631_messages_deleted), so no row of a post that stands is read. Its id is a
//     uuid's canonical spelling, the one a present row's id joins (store.CanonicalUUID) and the
//     one the arms write as c.id::text.
//   - text_bounds is each kind's boundary: the least r of its first $7 rows by r that the acting
//     person may see (refs.VisibleKind, bound at seen), since kinds leaves out every other row
//     before it ranks. The predicate is read as the rows come in order of r, so for $7 rows and
//     those the person may not see among them, not for every row. A kind with fewer such rows has
//     the least r of them all as its boundary, and keeps every row the person may see.
//   - text_candidates keeps all rows of text_standing at or above the boundary, including ties.
//     It is materialized so the join to the post's present row (text_posts) cannot pull that
//     read below the rank comparison.
//
// The post arms read text_posts and text_issues for those rows, and pass each row below its
// kind's boundary with its id and its rank alone. These rows still pass through kinds' visibility
// check, so matches and totals count the same rows. A visible row below the boundary ranks after
// at least $7 visible rows, so it reaches no leg. If the boundary is null, no row of that kind
// was visible in the first place.
//
// text_standing keeps the rows searchAsOfPosts and searchAsOfPostArms keep for a search that
// narrows by nothing but a project, by what the present rows hold. Nothing moves a post or an
// issue between projects (project_scope.go), so the project_key the fill wrote for a version (its
// event's, else its issue's, else its document's) is the project the arms of searchAsOfPostArms
// test. No route removes a post row: deletion marks a comment or message instead, and an
// artifact with posts cannot be removed. The keyword table holds only issue messages, and a
// message that stood at the cut is on an issue that stood at the cut.
// If a write starts removing posts or moving them between projects, revisit this bound and
// the stub rows it passes to the final ranking.
func searchAsOfBoundedPosts(seen int) string {
	matched := store.CanonicalUUID(`v.id`)
	standing := func(kind, deleted string) string {
		arm := `  select v.kind, v.id, v.r
    from text_matched v
   where v.kind = '` + kind + `' and ($2 = '' or v.project_key = $2) and ` + matched + ` is not null`
		if deleted != "" {
			arm += `
     and not exists (select from public.` + deleted + ` d where d.id = ` + matched + ` and d.deleted_at is not null)`
		}
		return arm
	}
	bound := func(kind string) string {
		return `  select '` + kind + `' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = '` + kind + `' order by w.r desc offset 0) s
              where ` + refs.VisibleKind(kind, "s.id", searchParam(seen)) + `
              order by s.r desc limit $7) top) as r`
	}
	kept := func(kind, columns, table, alias string) string {
		return `  select w.kind, ` + columns + `, w.r
    from text_candidates w
    join public.` + table + ` ` + alias + ` on ` + alias + `.id = w.id
   where w.kind = '` + kind + `'`
	}
	return `text_standing as materialized (
` + standing("comment", "comments") + `
  union all
` + standing("ask", "") + `
  union all
` + standing("message", "messages") + `
),
text_bounds as materialized (
` + bound("comment") + `
  union all
` + bound("ask") + `
  union all
` + bound("message") + `
),
text_candidates as materialized (
  select w.kind, w.id::uuid as id, w.r
    from text_standing w join text_bounds b on b.kind = w.kind and w.r >= b.r
),
text_posts as materialized (
` + kept("comment", "c.id, c.issue_key, c.artifact_id, c.created_at", "comments", "c") + `
  union all
` + kept("ask", "k.id, k.issue_key, k.artifact_id, k.created_at", "asks", "k") + `
  union all
` + kept("message", "m.id, m.issue_key, null::uuid, m.created_at", "messages", "m") + `
),
`
}

// searchAsOfIssues is text_issues: each issue at the cut (the issues shadow) that a post of
// text_posts names, read once however many of its posts match, and each post arm joins it in
// place of the shadow.
const searchAsOfIssues = `text_issues as materialized (
  select i.key, i.project_key, i.title, i.status, i.updated_at
    from issues i
   where i.key in (select p.issue_key from text_posts p)
),
`

// searchAsOfLiteral is the cut of versions as a timestamptz literal (asof.Cut.Literal). It comes
// from the time value alone, never from the text of a request, as the relation writes it.
func searchAsOfLiteral(versions store.TextVersions) string {
	return asof.CutAt(versions.Cut).Literal()
}

// searchAsOfKeywordLegs is searchKeywordLegs at the cut, a timestamptz literal: the same arms,
// filters and rank (searchKeywordRank), over the version of each item at the cut that the query
// matches (text_matched, searchAsOfVersions, which carries each match's rank as r) in place of the
// item's search column. The issue arm joins the issues shadow by the version's id. The comment,
// ask and message arms read text_posts and text_issues: what ranks a row, scores it and orders the
// page (own, r, updated_at and id) and what the filters read comes from there. They are
// searchAsOfBoundedPostArms for a search that ranks first (ranksFirst, searchAsOfBoundedPosts) and
// searchAsOfPostArms for one that reads each post kind's matches whole. The columns a hit only
// shows that a write changes - a comment's document as its anchor names it, an ask's documents and
// its typed block - are null here and read for the page's rows alone (searchAsOfShown).
func searchAsOfKeywordLegs(cut string, ranksFirst bool, kinds searchKinds) string {
	posts := searchAsOfPostArms
	if ranksFirst {
		posts = searchAsOfBoundedPostArms
	}
	rank := searchKeywordRank("v.search")
	issue := `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, v.r as r
    from text_matched v join issues i on i.key = v.id, q
   where v.kind = 'issue' and not (i.key = any(q.own_keys)) and ($2 = '' or i.project_key = $2)` +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince) + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ` + rank + `
    from q, unnest(q.own_keys) as named(key), issues i, text_versions v
   where i.key = named.key and v.kind = 'issue' and v.id = i.key and ($2 = '' or i.project_key = $2)` +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince)
	legs := joinKeywordSearchArms(kinds, [...]string{issue, "\n" + searchAsOfDocumentLegs(cut), posts[0], posts[1], posts[2]})
	if ranksFirst && kinds&asOfPostKinds != asOfPostKinds {
		legs = "select * from (" + legs + ") kept\n  union all\n" + searchAsOfBoundedTail
	}
	return legs
}

// searchAsOfCommentArm, searchAsOfAskArm and searchAsOfMessageArm are each post kind's arm at the
// cut up to its last join: the columns of the kind's arm in searchKeywordLegs, read from text_posts
// and text_issues. searchAsOfPostArms and searchAsOfBoundedPostArms hold them once and each ends
// an arm with a tail of its own: the project test and the row filters in a search that reads each
// post kind whole, the kind test alone in a search that ranks first.
const (
	searchAsOfCommentArm = `  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, null::uuid, c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, c.r
    from text_posts c
    left join text_issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key`
	searchAsOfAskArm = `  select 'ask' as kind, 'keyword', k.issue_key, null::uuid, null::uuid, k.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, coalesce(i.updated_at, k.created_at),
         false, k.r
    from text_posts k
    left join text_issues i on i.key = k.issue_key`
	searchAsOfMessageArm = `  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, m.r
    from text_posts m join text_issues i on i.key = m.issue_key`
)

// searchAsOfPostArms is the comment, ask and message arms at the cut for a search that reads each
// post kind's matches whole (searchAsOfPosts): each matched post of text_posts, with its issue at
// the cut from text_issues, narrowed by the project and the three filters as the present arms
// narrow (searchKeywordLegs).
var searchAsOfPostArms = [...]string{
	"\n" + searchAsOfCommentArm + `, q
   where c.kind = 'comment' and ($2 = '' or coalesce(i.project_key, p.key) = $2)` +
		searchRowFilters("i.status", "c.author", "coalesce("+searchAsOfEditedAt("comments", "c")+", c.created_at)", searchSince),
	"\n" + searchAsOfAskArm + `, q
   where k.kind = 'ask' and ($2 = '' or ` + searchAsOfAskProject + ` = $2)` +
		searchRowFilters("i.status", "k.author", "coalesce("+searchAsOfEditedAt("asks", "k")+", k.created_at)", searchSince),
	"\n" + searchAsOfMessageArm + `, q
   where m.kind = 'message' and ($2 = '' or i.project_key = $2)` +
		searchRowFilters("i.status", "m.author", "coalesce("+searchAsOfEditedAt("messages", "m")+", m.created_at)", searchSince),
}

// searchAsOfBoundedPostArms reads posts at or above their kind's boundary.
var searchAsOfBoundedPostArms = [...]string{
	"\n" + searchAsOfCommentArm + ` where c.kind = 'comment'`,
	"\n" + searchAsOfAskArm + ` where k.kind = 'ask'`,
	"\n" + searchAsOfMessageArm + ` where m.kind = 'message'`,
}

// The tail keeps the rank and identity of posts below the boundary so total remains exact.
const asOfPostKinds searchKinds = (1 << searchCommentKind) | (1 << searchAskKind) | (1 << searchMessageKind)
const searchAsOfBoundedTail = `  select w.kind, 'keyword', null::text, null::uuid, null::uuid, w.id, null::text,
         null::text, null::text[],
         null::text, null::text, null::text, null::text, null::text, null::timestamptz,
         false, w.r
    from text_standing w join text_bounds b on b.kind = w.kind
   where w.r < b.r`

// searchAsOfEditedAt is the edited_at at the cut of the post aliased post (a row of text_posts, or
// of the post's present table), read from table's shadow (comments, asks or messages) by the
// post's id. It is the one column the row filters read of a post that a write changes, and only
// the updated_since filter reads it, which searchRowFilters writes as `q.updated_since is null or
// ...`: a search that does not narrow by that filter stops at the first term and reads no shadow
// of a post for it.
func searchAsOfEditedAt(table, post string) string {
	return "(select x.edited_at from " + table + " x where x.id = " + post + ".id)"
}

// searchAsOfAskProject is the project the ask aliased k (a row of text_posts) belongs to at the
// cut, as the present ask arm reads it, coalesce(i.project_key, p.key): its issue's (i, a row of
// text_issues), else the project of its document (searchAsOfAskDocumentProject).
var searchAsOfAskProject = `coalesce(i.project_key, ` + searchAsOfAskDocumentProject + `)`

// searchAsOfAskDocumentProject is the project at the cut of the document of the ask aliased k: the
// document coalesce(artifact_id, block_artifact_id) names, which is the ask's own document where
// it has one, else the document its typed block was in at the cut. A write changes
// block_artifact_id, so the asks shadow gives it. Each reader reads it only for an ask its issue
// does not place: the keyword ask arm after its issue's project in a coalesce, which evaluates no
// value after the first that is not null (searchAsOfAskProject), the meaning ask arm's item map
// the same way, or for an ask of no issue alone (searchAsOfAsksOfProject), and the meaning ask
// arm's test of a window whose ask's issue does not exist at the cut (searchAsOfAskWindowProject).
// An ask has an issue or a document of its own, never both (asks_one_owner), so the shadow is read
// only for an ask whose issue is not at the cut.
const searchAsOfAskDocumentProject = `(
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))`

// searchAsOfDocumentLegs is searchDocumentKeywordLeg at the cut, a timestamptz literal: each
// document's newest version at the cut, the newest artifact_versions row with markdown whose
// insert began at or before the cut (the shadow). document_search holds each document's present
// newest version with markdown, and its created_at is that version's: trigger 20261101182454 and
// store.FillDocumentSearch both copy it from the version, and the boot's fill gives every document
// with markdown its row before the server serves. So a document's newest version at the cut is its
// present newest one exactly when that row's created_at is at or before the cut, and the two arms
// split the documents on it:
//
//   - At or before the cut: the row's own version, matched through document_search's GIN index.
//   - After the cut: the newest version at the cut, read through
//     artifact_versions_artifact_id_number_key, its own search column tested, which no index
//     holds.
//
// Each arm compares the row's created_at with the cut in place of reading the document's newest
// version at the cut to compare numbers: the second arm read it for every document, 43,910 probes
// of artifact_versions_artifact_id_number_key and 1.6 s of the first run of the keyword-only
// statement for `issue` at the newest event of a copy of production's event log, to find the
// documents whose newest version came later, of which that cut has none. Both arms carry the
// present arm's columns, filters and rank.
func searchAsOfDocumentLegs(cut string) string {
	columns := `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + searchKeywordRank("v.search")
	return columns + `
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and v.search @@ q.tsq and ($2 = '' or p.key = $2) and v.created_at <= ` + cut +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince) + `
  union all
` + columns + `
    from document_search d
    join artifacts a on a.id = d.artifact_id
    cross join lateral (select n.number, n.created_at, n.search from artifact_versions n
                         where n.artifact_id = a.id and n.markdown is not null
                         order by n.number desc limit 1) v
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and d.created_at > ` + cut + ` and v.search @@ q.tsq and ($2 = '' or p.key = $2)` +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince)
}

// searchAsOfTexts is the page's texts at a cut (searchPageAndTailReading): a document hit's
// newest version at the cut (the artifact_versions shadow); an ask hit's text as the present
// reads it (askSearchTextOf), over the ask as the asks shadow gives it at the cut, whose answer is
// the one its newest state event at the cut carries, so an ask resolved at the cut shows no answer,
// as the present shows none for an ask resolved now; and every other hit's version in the keyword
// table at the cut, the text its arm matched. The keyword table's version of an ask holds the
// answer of the event that wrote it, and a resolution writes no version, so that version shows the
// answer of an ask resolved after it was answered. It is a var, not a const, because
// askSearchTextOf builds it, as it builds searchPresentTexts.
var searchAsOfTexts = `  -- At a cut, each hit's text as it stood at the cut: a document's newest version at the cut, an
  -- ask's text from the asks shadow, as the present reads it, and every other kind's version in
  -- the keyword table, which its arm matched.
  left join lateral (
    select case r.kind
      when 'document' then (select v.markdown from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1)
      when 'ask' then (select ` + askSearchTextOf("k") + ` from asks k where k.id = r.id::uuid)
      else (select tv.body from text_versions tv where tv.kind = r.kind and tv.id = r.id)
    end as text
  ) txt on true
`

// searchAsOfRankedPage is the name that searchPageAndTailReading gives the ranked page at a cut,
// and searchAsOfShown reads the page from it. One constant names it in both, so the two cannot
// differ.
const searchAsOfRankedPage = "ranked_page"

// searchAsOfShown is the page at a cut (searchPageAndTailReading's shown): the ranked page, with
// the columns a comment's or an ask's hit shows read for the page's rows alone, from the shadows.
// They are the columns a write changes - a comment's anchor, an ask's typed block and the
// document it is in - which the keyword arms leave null (searchAsOfKeywordLegs), since reading
// them there read the shadow of every match. No order reads them, so reading them after the page
// is cut moves no row. They are what the present arms answer: a comment's document, its own or
// its anchor's; an ask's owner document where it has no issue, its document (its own, its block's
// or its anchor's), its typed block while that block is a node of the graph (askBlockNodeSQL), and
// the project, slug and name of its own or its block's document. A meaning arm's row carries the
// same values from the same shadows, so its rows take them from here too.
var searchAsOfShown = `,
page as (
  select r.kind, r.issue_key,
         case r.kind when 'ask' then shown_ask.owner_artifact_id else r.owner_artifact_id end as owner_artifact_id,
         case r.kind when 'ask' then shown_ask.artifact_id when 'comment' then shown_comment.artifact_id else r.artifact_id end as artifact_id,
         r.id, case r.kind when 'ask' then shown_ask.block_id else r.block_id end as block_id, r.covers,
         r.issue_title, r.issue_status,
         case r.kind when 'ask' then shown_ask.owner_project else r.owner_project end as owner_project,
         case r.kind when 'ask' then shown_ask.owner_slug else r.owner_slug end as owner_slug,
         case r.kind when 'ask' then shown_ask.owner_name else r.owner_name end as owner_name,
         r.updated_at, r.score, r.own_lead
    from ` + searchAsOfRankedPage + ` r
    left join lateral (
      select case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
             coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `) as artifact_id,
             ` + askBlockNodeSQL + ` as block_id,
             p.key as owner_project, a.slug as owner_slug, a.name as owner_name
        from asks k
        left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
        left join projects p on p.key = a.project_key
       where r.kind = 'ask' and k.id = ` + store.CanonicalUUID(`r.id`) + `
      offset 0
    ) shown_ask on true
    left join lateral (
      select coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid) as artifact_id
        from comments c
       where r.kind = 'comment' and c.id = ` + store.CanonicalUUID(`r.id`) + `
      offset 0
    ) shown_comment on true
)`

// searchAsOfQuery is searchQuery at the cut of versions: the same parameters, the acting
// credential at searchSeenParam among them, over the keyword legs at the cut
// (searchAsOfKeywordLegs), their texts (searchAsOfTexts) and the page that reads what a hit shows
// (searchAsOfShown). Which nodes the acting person may see is read as it stands now
// (refs.VisibleKind and refs.VisibleEnd over graph_nodes, which keeps no history), so a past-time
// search answers no node the reader may not see today. ranksFirst is whether the search ranks each
// post kind first (searchParameters.ranksFirstAtACut), which chooses how the post arms read their
// posts (searchAsOfVersions): a statement built with ranksFirst true applies none of the three
// filters to its posts, so it serves only a search that narrows by none of them.
func searchAsOfQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds) string {
	return searchQOpener(9) + searchAsOfVersions(versions, ranksFirst, searchSeenParam, kinds) +
		searchQueryBodyReading(searchAsOfKeywordLegs(searchAsOfLiteral(versions), ranksFirst, kinds.candidateKinds()), searchFusedSQL, kinds.exclusion(), searchAsOfTexts, searchAsOfShown, searchSeenParam)
}

// searchAsOfMeaningQuery is searchQueryMeaning at the cut of versions: the same seventeen
// parameters, over searchAsOfMeaningBody. Each meaning arm joins its owner and narrows by the
// project and the three filters inside its candidate limit, as the joined shape does
// (meaningOneProjectJoined), which answers for every row whether or not the fill of
// embeddings.project_key labelled it, and each walks the windows of every project. ranksFirst
// chooses its keyword legs' reading of the posts, as it does searchAsOfQuery's. It is the
// statement of a search at a cut that names no project, or that names one before the fill is done
// (meaningStatementAtACut).
func searchAsOfMeaningQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds) string {
	return searchAsOfMeaningQueryWalking(versions, ranksFirst, meaningEveryProject, kinds)
}

// searchAsOfMeaningScopedQuery is searchAsOfMeaningQuery with each arm's walk narrowed to the one
// project $2 names, by the window's own column (searchAsOfWindows under meaningOneProject), as
// meaningOneProject narrows each candidate CTE at the present: the statement of a search at a cut
// that names one project once the fill has labelled every window (meaningStatementAtACut). Each
// arm's test keeps its project predicate on the owner it joins, as searchAsOfMeaningQuery's does,
// or, in the item maps of the ask and message arms, on the post's own issue or document
// (searchAsOfAsksOfProject, searchAsOfMessagesOfProject), which keeps the same posts but for one
// shape: an ask of an issue of another project that does not exist at the cut, with its block in
// a document of $2. searchAsOfMeaningQuery keeps that ask, as main's statement of every project
// kept it, and this walk does not read its window, which is of its issue's project, as main's
// statement of one project did not (searchAsOfAskWindowProject). So the walk only leaves out
// windows that test refuses or that are of another project, and both statements keep the same
// windows in the same order but such an ask's.
func searchAsOfMeaningScopedQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds) string {
	return searchAsOfMeaningQueryWalking(versions, ranksFirst, meaningOneProject, kinds)
}

// searchAsOfMeaningQueryWalking is searchAsOfMeaningQuery with each arm's walk reading the
// windows of scope (searchAsOfWindows): meaningEveryProject for every project's, meaningOneProject
// for those of the project $2 names.
func searchAsOfMeaningQueryWalking(versions store.TextVersions, ranksFirst bool, scope meaningProjectScope, kinds searchKinds) string {
	return searchQOpener(12) + searchAsOfVersions(versions, ranksFirst, searchMeaningSeenParam, kinds) +
		searchAsOfMeaningBody(searchAsOfLiteral(versions), ranksFirst, scope, kinds.exclusion(), searchMeaningSeenParam, kinds.candidateKinds())
}

// searchAsOfMeaningBody is searchQueryMeaningBody at the cut, a timestamptz literal: each meaning
// arm keeps a window only when the window was embedded at or before the cut with the query's
// model identity ($11), since a window embedded later was pending at the cut (D1), and only when
// its item did not change after the cut. The item's version at the cut (text_versions) is
// compared with its present row, as text and version and never as vectors: an edit of case or
// punctuation alone keeps the vector, and the fill lags, so the time a version ended is no
// evidence.
//
//   - An issue: its title, and its primary document and that document's version, equal the
//     present title, the present primary document and its newest version.
//   - A document: its newest version at the cut is its present newest version.
//   - A comment, a message or an ask: its text equals the present text (an ask's question, a
//     space and ask_search_suffix of its options and answer), and a post has no present
//     deleted_at.
//
// Each arm's limit counts only windows whose items pass every test. The test carries the columns
// needed by the arm, so projection does not read each item again. Every arm but the issue arm
// reads its kept windows' issues after the walk, once per distinct issue (searchAsOfKeptIssues).
// Its test reads an issue only for a filter that needs it: the project filter reads the issue's
// project_key from its present row (searchAsOfIssueProject), and the status filter reads the
// status at the cut, only in a search that narrows by a status (searchAsOfIssueStatus). The
// message arm tests, for each window the walk tests, whether the message's issue exists at the
// cut (searchAsOfEntryIssueAtCut), and the ask arm does so for an ask with an issue in a search
// that names a project, as main's joins of the issue at the cut did before the limit: the message
// arm keeps no window of a message whose issue does not exist at the cut, and the ask arm reads
// the project of such an ask from its document (searchAsOfAskWindowProject). scope selects the
// projects each walk reads (searchAsOfWindows), and the posts the ask and message arms test
// (searchAsOfPostWindows).
//
// Post tests compare their text version at the cut with their present text. Immutable post
// columns come from present rows, and edited_at is read from a shadow only for updated_since.
// The page reads anchors, ask documents and ask blocks from the shadows (searchAsOfShown);
// the ask's project filter reads its shadow only when its issue does not decide the project.
// A document uses the artifacts shadow, including its name at the cut, and its present newest
// version only if that version was made at or before the cut. Delete marks are always present
// values, as in store.TextVersions.SQL.
//
// The keyword legs are the ones at the cut (searchAsOfKeywordLegs, whose reading of the posts
// ranksFirst chooses), the snippets come from the texts at the cut (searchAsOfTexts) and the page
// reads what a hit shows (searchAsOfShown). seen is the parameter the acting credential is bound
// at: each walk's test binds its own kind's visibility predicate, as searchQueryMeaningBody's
// candidate CTEs do before their limits, so a node the acting person may not see takes no place
// in the cut. Every arm binds it as one set of the hidden nodes of its kind, read through
// graph_nodes_hidden once for the search (searchAsOfVisibleItem), and not as refs.VisibleKind's
// probe of graph_nodes by its primary key for each window it tests, which put the comment arm over
// the bound of 1.5 times the present's reads (searchAsOfVisibleItem says why). The issue and
// comment arms test the set before they read a window's item (searchAsOfWindows' visible), the
// document arm in its test, over the document's ref_key, and the ask and message arms in their
// walk and in their item map (searchAsOfPostWindows). exclude is the kinds the search leaves out
// (searchKinds.exclusion), applied where the arms meet as searchQueryMeaningBody applies it.
func searchAsOfMeaningBody(cut string, ranksFirst bool, scope meaningProjectScope, exclude string, seen int, kinds searchKinds) string {
	project := meaningOneProjectJoined.candidateProject
	issueThen := searchAsOfRowThen("issues", "present_issue", "i", "key", asof.IssueUnchangedAfter("present_issue", cut),
		"key", "project_key", "title", "status", "created_by", "updated_at")
	issue := `meaning_issue_candidates as (
  select w.item as issue_key, w.item as id, w.kept->>'title' as issue_title, w.kept->>'status' as issue_status,
         (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + searchAsOfWindows("issue", cut, `e.id`, scope, "", searchAsOfVisibleItem("issue", "e.id", seen),
		`jsonb_build_object('title', i.title, 'status', i.status, 'updated_at', i.updated_at)`, `
                from (
                  select present_issue.*
                    from public.issues present_issue
                    join `+searchAsOfVersionAt("issue", "present_issue.key", "n.body, n.spec_artifact_id, n.spec_version", cut)+` on v.body = present_issue.title
                    left join public.artifacts present_spec on present_spec.issue_key = present_issue.key and present_spec.is_primary
                   where present_issue.key = e.id
                     and v.spec_artifact_id is not distinct from present_spec.id
                     and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)
                  offset 0
                ) present_issue`+issueThen+`, q
               where true`+
			project("i.project_key")+searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince), "limit $7") + `
),
` + searchMeaningIssueProjection
	statusThen := func(key string) string {
		return "(select " + searchAsOfIssueStatus("present_issue", cut) +
			" from public.issues present_issue where present_issue.key = " + key + ")"
	}
	document := searchAsOfKeptIssues("document", cut, `w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers,
         w.kept->>'owner_project' as owner_project, w.kept->>'owner_slug' as owner_slug, w.kept->>'owner_name' as owner_name`,
		searchAsOfWindows("document_block", cut, windowOwnerUUID, scope, "", "true",
			`jsonb_build_object('issue_key', a.issue_key, 'owner_project', p.key, 'owner_slug', a.slug, 'owner_name', a.name,
                   'created_at', v.created_at)`, `
                from artifacts a
                join meaning_projects p on p.key = a.project_key
                join lateral (select v.number, v.created_at from public.artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true, q
               where a.id = `+windowOwnerUUID+` and a.kind = 'doc'
                 and v.created_at <= `+cut+`
                 and `+searchAsOfVisibleItem("artifact", "a.ref_key", seen)+
				project("p.key")+searchRowFilters(statusThen("a.issue_key"), "a.created_by", "v.created_at", searchSince), searchWindowLimit)) + `,
` + searchMeaningDocumentProjection
	// Compare text before reading state. A creating event at or before the cut is required as
	// well (asof.CommentCreatedAtCut): a seeded or retained comment can get an edit version
	// without one. Owner, author and creation time never change; only updated_since reads
	// edited_at, and the page reads the shown anchor.
	comment := searchAsOfKeptIssues("comment", cut, `w.kept->>'issue_key' as issue_key, (w.kept->>'artifact_id')::uuid as artifact_id,
         w.kept->'anchor' as anchor, w.item as id, w.window_id, w.covers, w.kept->>'owner_project' as owner_project,
         w.kept->>'owner_slug' as owner_slug, w.kept->>'owner_name' as owner_name`,
		searchAsOfWindows("comment_block", cut, windowItemUUID, scope, "", searchAsOfVisibleItem("comment", windowItemUUID+"::text", seen),
			`jsonb_build_object('issue_key', c.issue_key, 'artifact_id', c.artifact_id, 'anchor', c.anchor, 'owner_project', p.key,
                   'owner_slug', a.slug, 'owner_name', a.name, 'created_at', c.created_at)`, `
                from (
                  select present_comment.*
                    from public.comments present_comment
                    join `+searchAsOfVersionThen("comment", "present_comment", cut)+` on v.body = present_comment.body
                   where present_comment.id = `+windowItemUUID+` and present_comment.deleted_at is null
                  offset 0
                ) c
                left join artifacts a on a.id = c.artifact_id
                left join meaning_projects p on p.key = a.project_key, q
               where `+asof.CommentCreatedAtCut("c", cut)+
				project("coalesce("+searchAsOfIssueProject("c.issue_key")+", p.key)")+
				searchRowFilters(statusThen("c.issue_key"), "c.author", "coalesce("+searchAsOfEditedAt("comments", "c")+", c.created_at)", searchSince), searchWindowLimit)) + `,
` + searchMeaningCommentJoinedProjection + ",\n"
	// The ask and the message arms test each post once for all its windows (searchAsOfPostWindows),
	// and read no issue at the cut in that test: the project filter reads the issue's project_key
	// from its present row (searchAsOfIssueProject), and an ask of no issue the project of its
	// document (searchAsOfAskDocumentProject); the status filter reads the status at the cut only
	// in a search that narrows by a status. What a window's issue at the cut decides each arm tests
	// for each window after its map lookup, before the limit: the message arm drops a window whose
	// message's issue does not exist at the cut (searchAsOfEntryIssueAtCut), and the ask arm takes
	// the project of an ask whose issue does not exist at the cut from its document
	// (searchAsOfAskWindowProject). Each arm reads the title, the status and the updated_at of its
	// kept windows' issues after its walk (searchAsOfKeptIssues). The ask's document, anchor and
	// block are display-only, and the page reads them from the shadow (searchAsOfShown). A search
	// of one project tests that project's posts alone (searchAsOfAsksOfProject,
	// searchAsOfMessagesOfProject); every other search keeps every post in its map, and tests the
	// project of each where it names one, the ask arm also keeping an ask whose block is in a
	// document of that project (searchAsOfAsksOfEveryProject).
	askProject := " and " + searchAsOfAsksOfEveryProject
	messageProject := project(searchAsOfIssueProject("m.issue_key"))
	if scope == meaningOneProject {
		askProject, messageProject = " and "+searchAsOfAsksOfProject, " and "+searchAsOfMessagesOfProject
	}
	ask := searchAsOfKeptIssues("ask", cut, `w.kept->>'issue_key' as issue_key, null::uuid as artifact_id, null::uuid as block_artifact_id,
         null::jsonb as anchor, w.item as id, null::text as block_id, w.window_id, w.covers,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name`,
		searchAsOfPostWindows("ask_part", cut, "k.id", scope,
			searchAsOfVisibleItem("ask", windowItemUUIDOf("x")+"::text", seen),
			`jsonb_build_object('issue_key', k.issue_key, 'created_at', k.created_at)`, `
                from public.asks k
                join `+searchAsOfVersionThen("ask", "k", cut)+`
                  on v.body = k.question || ' ' || ask_search_suffix(k.options, k.answer), q
               where `+searchAsOfVisibleItem("ask", "k.id::text", seen)+askProject+
				searchRowFilters(statusThen("k.issue_key"), "k.author", "coalesce("+searchAsOfEditedAt("asks", "k")+", k.created_at)", searchSince),
			searchAsOfAskWindowProject(cut, scope), searchWindowLimit)) + `,
` + searchMeaningAskProjection
	message := searchAsOfKeptIssues("message", cut, `w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers`,
		searchAsOfPostWindows("message_block", cut, "m.id", scope,
			searchAsOfVisibleItem("message", windowItemUUIDOf("x")+"::text", seen),
			`jsonb_build_object('issue_key', m.issue_key)`, `
                from public.messages m
                join `+searchAsOfVersionThen("message", "m", cut)+` on v.body = m.body, q
               where m.deleted_at is null and m.created_at <= `+cut+`
                 and `+searchAsOfVisibleItem("message", "m.id::text", seen)+messageProject+
				searchRowFilters(statusThen("m.issue_key"), "m.author", "coalesce("+searchAsOfEditedAt("messages", "m")+", m.created_at)", searchSince),
			searchAsOfEntryIssueAtCut(cut), searchWindowLimit)) + `,
` + searchMeaningMessageProjection
	return searchAsOfProjects + joinMeaningSearchArms(kinds, [...]string{issue, document, comment, ask, message}) +
		searchMeaningRankedPage(searchAsOfKeywordLegs(cut, ranksFirst, kinds), searchFusedSQL, exclude, searchAsOfTexts, searchAsOfShown, seen, kinds)
}

// searchAsOfWindows is one meaning arm's walk at the cut, under the alias w: the windows of
// embeddings of kind embedded at or before the cut with the query's model, of every project under
// scope meaningEveryProject and of the project $2 names under meaningOneProject, nearest to the
// query's embedding ($9) first, each kept only when check holds of it, until limit of them are
// kept. check is the from list and the where clause of a select over the window e: the window's
// item, its version at the cut, its present row and the arm's filters, which the arm joined and
// filtered before. kept is what that select answers for a window that passes, a jsonb object of
// the columns the arm projects of the window's item, its issue and its document, and the walk
// keeps a window only where kept is not null: an arm's jsonb_build_object answers an object, and
// the lookup an item map passes (searchAsOfPostWindows) answers null for an item the map does not
// hold, and for one whose issue at the cut fails that function's held. Each kept window carries
// its id, its covers, its distance, item, an expression over e that gives the item's key, and
// kept, so the arm reads no item again for the windows it keeps.
//
// Each walk has three levels. The inner one orders the windows under their cheap filters;
// OFFSET 0 prevents outer tests from moving into it. The middle
// level's scalar test answers kept or null. Its OFFSET 0 prevents the outer kept-is-not-null
// filter from duplicating that test. The outer level filters and limits. Each level reads one
// relation, so the planner passes the LIMIT down and can plan an ordered index scan for its first
// rows. A join beside that walk would plan it for full retrieval instead.
//
// The ask and message arms use the same walk, with a shared per-item test result
// (searchAsOfPostWindows) and a test of each window's issue at the cut beside it. Their metadata
// joins cannot read embeddings again or change the scan's order among tied distances.
//
// visible is a test over e alone that the walk makes before check: the issue and comment arms'
// test of the window's item against the set of their kind's hidden nodes (searchAsOfVisibleItem,
// which says why it is that set and not a probe of graph_nodes by its primary key for each
// window), or true for an arm whose check reads the node's address first (the document arm's
// ref_key) or that tests it in its item map (searchAsOfPostWindows). windowFilter is an optional
// predicate over x, applied before distance projection and sorting: the ask and message arms'
// test of the window's item against the same set of their kind (searchAsOfVisibleItem).
func searchAsOfWindows(kind, cut, item string, scope meaningProjectScope, windowFilter, visible, kept, check, limit string) string {
	walk := ""
	if scope == meaningOneProject {
		// The window's own column, as meaningOneProject reads it at the present (migration
		// 20261109120000). Once the fill is done every window carries the project of its item, and
		// no route moves an item between projects (project_scope.go), so a window's present project
		// is its item's project at the cut.
		walk = " and x.project_key = $2"
	}
	if windowFilter != "" {
		walk += " and " + windowFilter
	}
	windows := `
              select x.id, x.covers, x.embedding <=> $9::vector as distance
                from embeddings x
               where x.kind = '` + kind + `' and x.embedding is not null and x.model = $11 and x.embedded_at <= ` + cut + walk + `
               order by x.embedding <=> $9::vector
              offset 0`
	return `(
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, ` + item + ` as item, e.distance,
                 case when ` + visible + ` then (select ` + kept + check + `
                   limit 1) end as kept
            from (` + windows + `
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       ` + limit + `
    ) w`
}

// searchAsOfVisibleItem is the visibility test of every meaning arm at the cut, over the node of
// kind whose id id names: id is not in the set of the nodes of kind the acting person may not see.
// All five arms bind it: the issue and comment arms before they read a window's item
// (searchAsOfWindows' visible), the document arm in its test, over the document's ref_key, and the
// ask and message arms in their walk (its windowFilter), before its sort, and in their item map
// (searchAsOfPostWindows), so that for a reader who may see few of the kind's items a hidden
// window takes no test and no place.
//
// The set reads the rows of graph_nodes_hidden of kind (migration 20261207023303), once for the
// search, as an uncorrelated hashed subplan. That index holds the nodes whose visibility is not
// 'project', and refs.VisibleKind refuses a node only where its visibility is 'author' and the
// reader is not its author, so the index holds every node the set can hold. The set's query states
// the index's predicate through refs.MayBeRefusedRow, word for word, so the planner matches the
// index with no proof of its own; the conjunct changes no answer, since VisibleKindRow refuses no
// 'project' node. TestAMeaningSearchAtACutCountsNoWindowOfAnItemItsReaderMayNotSee holds each
// arm's read of the set to that index.
//
// This read takes the place, on purpose, of the probe of graph_nodes by its primary key for each id
// that refs.VisibleKind makes and that refs' visibleWhere says every read binds: do not put the
// probe back in an arm at the cut. At the cut each arm tests more windows than its walk at the
// present does, since it also tests each window whose item changed after the cut and then drops
// it, and the probe reads about 4 blocks for each window tested. In the issue, comment and document
// arms it put the comment arm at 1.75 to 1.95 times the blocks the same arm reads at the present,
// over the bound of 1.5 (cutReadsBound), in TestASearchAtACutReadsWithinThePresentBoundWhenNearestItemsFail.
// The set costs the hidden nodes of the kind, read once, however many windows an arm tests.
//
// The set keeps VisibleKind's rule: it holds the nodes of kind for which VisibleKindRow is false,
// the nodes VisibleKind refuses, and no other. Graph ids are non-null, so not in is true of every
// id the set does not hold, a node the store holds no row for among them, which VisibleKind passes
// as visible. An id that is null names no item, and the arm's test drops its window either way.
func searchAsOfVisibleItem(kind, id string, seen int) string {
	return id + ` not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = '` + kind + `' and ` + refs.MayBeRefusedRow(kind, "item_node") + `
                      and not ` + refs.VisibleKindRow(kind, "item_node", searchParam(seen)) + `)`
}

// searchAsOfPostWindows shares each ask's or message's test across its windows without joining
// anything beside the ordered walk. The item joins run once into a materialized map; each window
// looks up only its item's entry, under the alias entry, and passes where that entry is not null
// and held, a test over entry that the walk makes for such a window alone, holds. A window whose
// entry is missing or fails held gives SQL null and consumes no candidate place. Keeping these
// joins out of the walk preserves its scan and tied-distance order, and prevents a join estimate
// from making embeddings the inner side for every item. The map is fetched by an uncorrelated
// scalar subquery, so an InitPlan can hold the one object for all windows instead of scanning
// even a one-row, spilled CTE again for every lookup; OFFSET 0 keeps the lookup a subquery of its
// own, so held and the window's kept read the one value it gives.
//
// The map tests every post of its scope before the walk, where a test of each window tests only
// the windows the walk reaches. So the map reads no issue at the cut: its project filter reads
// the issue's present project_key (searchAsOfIssueProject), its status filter reads the status at
// the cut only in a search that narrows by a status (searchAsOfIssueStatus), and the arm reads the
// issues of the windows it keeps after its walk (searchAsOfKeptIssues). held is where a window's
// issue at the cut decides whether the window passes: the walk's middle level makes it for each
// window it tests, as main's walk tested each window, so it reads an issue once for each window
// the walk reaches before its limit, never once for each post of the scope. The message arm's held
// is the test that its message's issue exists at the cut (searchAsOfEntryIssueAtCut), the ask
// arm's the project of an ask whose issue does not (searchAsOfAskWindowProject). In a search of
// one project (meaningOneProject) the scope is that project's posts (searchAsOfAsksOfProject,
// searchAsOfMessagesOfProject); in every other search it is every post, as the walk reads every
// project's windows.
func searchAsOfPostWindows(kind, cut, key string, scope meaningProjectScope, windowFilter, kept, check, held, limit string) string {
	return `(
      with item_tests as materialized (
        select jsonb_object_agg(` + key + `::text, ` + kept + `) as kept` + check + `
      )
      select w.window_id, w.covers, w.item, w.distance, w.kept
        from ` + searchAsOfWindows(kind, cut, windowItemUUID, scope, windowFilter, "true", "entry.kept", `
                  from (select (select t.kept from item_tests t) -> (`+windowItemUUID+`)::text as kept offset 0) entry
                 where case when entry.kept is null then false else `+held+` end`, limit) + `
    ) w`
}

// searchAsOfEntryIssue is the key of the issue of the post whose map entry a post window looked
// up, under the alias entry (searchAsOfPostWindows): the issue_key that the ask and message arms'
// entries carry, null for an ask of no issue.
const searchAsOfEntryIssue = `(entry.kept->>'issue_key')`

// searchAsOfEntryIssueAtCut is the test that the issue of a post window's map entry exists at the
// cut, a timestamptz literal (asof.IssueAtCut): a whole-issue event of it is at or before the
// cut, or its present row is unchanged after the cut, which is where main's arms, reading the
// issue through searchAsOfRowThen's two joins, found a row for it. It is the message arm's held:
// main's message arm joined the issue at the cut with an inner join, so a window whose message's
// issue does not exist at the cut failed main's test before the limit, as it fails the walk's
// test here. Such an issue is a row with no whole-issue event whose updated_at is after the cut
// (asof.IssueUnchangedAfter names the writers that leave one). The ask arm reads it in
// searchAsOfAskWindowProject.
func searchAsOfEntryIssueAtCut(cut string) string {
	return asof.IssueAtCut(searchAsOfEntryIssue, cut)
}

// searchAsOfAskWindowProject is the ask arm's held (searchAsOfPostWindows) in the statement of
// scope, at the cut, a timestamptz literal. Main's ask arm joined the issue at the cut with a left
// join and read an ask's project as coalesce(i.project_key, <its document's project>), i being the
// issue at the cut. So in a search that names a project, an ask window whose ask has an issue
// passes only where that issue exists at the cut (searchAsOfEntryIssueAtCut) and is of the project
// $2 names, or where it does not exist at the cut and the ask's document's project
// (searchAsOfAskDocumentProject) is that project. An ask with an issue has no document of its own
// (asks_one_owner), so that document is its block's, and an ask with no block has none: its
// project reads null, and its window does not pass. An ask of no issue, and every ask of a search
// that names no project, pass as the map passed them, and only an ask with an issue in a search
// that names a project reads its issue at the cut here.
//
// In the statement of one project (meaningOneProject) the map keeps an ask with an issue only where
// that issue's present project is $2 (searchAsOfAsksOfProject), so an ask whose issue exists at the
// cut passes here with no read of its project. That drops no window main's test could keep,
// whatever the project of the ask's document, because the walk reads only the windows of that
// project, on main's side and here alike (searchAsOfWindows, x.project_key = $2):
//
//   - An ask window's embeddings.project_key is coalesce(i.project_key, a.project_key): its ask's
//     present issue's project, else the project of the document that holds its block
//     (store/migrations/20261109120000_embeddings_project_key.up.sql, the ask_part rule of
//     embeddings_owner_project_key's header and that function's ask_part arm).
//   - The column keeps that value: embeddings_enqueue_window writes it with each write of a
//     window's text, from that function (the same migration), and a row inserted with none takes
//     it from the same function (20261110064913_embeddings_project_key_label.up.sql). No write
//     changes an issue's project_key or an ask's issue_key (the header of 20261109120000, and
//     project_scope.go), and the one write that moves an ask with an issue to another document,
//     docs' issueRestore.moveRows (decision_restore.go), leaves the rule reading the same issue.
//   - So an ask with an issue is walked only in a search of its issue's present project, and
//     within that project the document's project this test reads is what main's coalesce read
//     with i null.
//
// The argument does not rely on where the block's document is: cmd/dispatch-seed writes block
// asks whose document is another project's (its planAsks and planDocuments, plan.go), and no
// route does (docs' createAskBlock takes the ask's issue from its block's document,
// lockArtifactOwner; moveRows moves an ask to its own issue's spec).
//
// The statement whose walk reads every project's windows (meaningEveryProject) has no such
// argument: it serves a search that names a project before the embeddings project_key fill is
// done (meaningStatementAtACut), and its walk reads the windows of an ask whose issue is of
// another project. Its map also keeps an ask with an issue whose block is in a document of $2
// (searchAsOfAsksOfEveryProject), and here an ask whose issue exists at the cut passes only where
// that issue's present project, which no write changes (searchAsOfIssueProject), is $2: one more
// read of an issue's row for each window of such an ask that the walk tests, paid only by that
// statement, so only until the fill is done. So that statement keeps the seeded ask main's test
// kept, of an issue of another project that does not exist at the cut and with its block in a
// document of $2, and drops each ask main's test dropped.
func searchAsOfAskWindowProject(cut string, scope meaningProjectScope) string {
	issueProject := "true"
	if scope != meaningOneProject {
		issueProject = searchAsOfIssueProject(searchAsOfEntryIssue) + " = $2"
	}
	return `(case when ` + searchAsOfEntryIssue + ` is null or $2 = '' then true
                       when ` + searchAsOfEntryIssueAtCut(cut) + ` then ` + issueProject + `
                       else (select ` + searchAsOfAskDocumentProject + ` = $2 from public.asks k where k.id = ` + windowItemUUID + `)
                  end)`
}

// searchAsOfIssueProject is the project_key of the issue whose key key names, read from the
// issue's present row by its primary key, and null where key is null. No write changes an issue's
// project_key after its insert (searchAsOfRowThen), so it is the issue's project at the cut too.
func searchAsOfIssueProject(key string) string {
	return "(select present_issue.project_key from public.issues present_issue where present_issue.key = " + key + ")"
}

// searchAsOfProjectIssues is the key of each issue of the project $2 names, read from the issues'
// present rows, whose project_key no write changes (searchAsOfIssueProject).
const searchAsOfProjectIssues = `(select present_issue.key from public.issues present_issue where present_issue.project_key = $2)`

// searchAsOfAsksOfProject and searchAsOfMessagesOfProject are the project tests of the ask and
// message arms' item maps (searchAsOfPostWindows) in the statement of one project
// (meaningOneProject): each keeps the posts of the project $2 names and no other, by the post's
// own columns, so it runs at the scan of the posts' table, and no post of another project reaches
// the test's read of its version at the cut. A post on an issue is of its issue's project
// (searchAsOfProjectIssues), and an ask of no issue is of its document's project
// (searchAsOfAskDocumentProject), which the case reads for such an ask alone. That is how the
// project filter of searchAsOfMeaningQuery's maps reads them, so the map keeps the posts that
// filter keeps, but for an ask whose issue is of another project and whose block is in a
// document of $2, which that filter keeps too (searchAsOfAsksOfEveryProject): such an ask's
// window is of its issue's project, and the walk of the statement of one project does not read
// it (searchAsOfAskWindowProject).
//
// Each opens with the test that $2 is empty, never true in a statement of one project: under the
// or, PostgreSQL keeps the in a hashed subplan of the scan, which reads the project's issues once.
// An in at the top of the where clause it would plan as a semi-join, whose place among the test's
// joins is the planner's to choose.
const (
	searchAsOfAsksOfProject = `($2 = '' or k.issue_key in ` + searchAsOfProjectIssues + `
                   or case when k.issue_key is null then ` + searchAsOfAskDocumentProject + ` = $2 end)`
	searchAsOfMessagesOfProject = `($2 = '' or m.issue_key in ` + searchAsOfProjectIssues + `)`
)

// searchAsOfAsksOfEveryProject is the project test of the ask arm's item map in the statement whose
// walk reads every project's windows (meaningEveryProject), which a search that names a project
// runs before the embeddings project_key fill is done (meaningStatementAtACut). Where $2 names a
// project, main's test kept an ask whose coalesce(i.project_key, <its document's project>) is $2,
// i being its issue at the cut, and this walk reads the window of an ask of every project. So the
// map keeps an ask of no issue whose document is of $2, an ask whose issue's present project is
// $2, and an ask with an issue whose block is in a document of $2 now (searchAsOfAskBlockProject):
// every ask main's test could keep, since an ask with an issue has no document of its own but its
// block's (asks_one_owner), and its block's document now is of the project its block's document
// was of at the cut. The window's test decides which of the last two the ask is
// (searchAsOfAskWindowProject): the issue's project where the issue exists at the cut, else the
// document's project at the cut.
//
// Of the asks of another project it reads what the map read before it kept asks by their blocks,
// one probe of issues_pkey for an ask with an issue and its document's project at the cut for an
// ask of none, and beside that one probe of artifacts_pkey for each ask with an issue and a block,
// which reads no shadow. Only this statement pays it, so only until the fill is done, and with $2
// empty it reads nothing, opening with that test as searchAsOfAsksOfProject does.
var searchAsOfAsksOfEveryProject = `($2 = '' or coalesce(` + searchAsOfIssueProject("k.issue_key") + `, ` + searchAsOfAskDocumentProject + `) = $2
                   or case when k.issue_key is not null then ` + searchAsOfAskBlockProject + ` = $2 end)`

// searchAsOfAskBlockProject is the project of the document that holds the block of the ask aliased
// k now, read from the present rows, the ask's block_artifact_id and that document's project_key
// by artifacts_pkey, and null for an ask with no block. It is the project of every document the
// ask's block was ever in, so of its block's document at any cut where it had one, which the asks
// shadow gives from its newest state payload's block_artifact, else from the row (asof's
// asksShadow):
//
//   - Two writes give block_artifact_id a value. An ask block's insert, docs' createAskBlock or
//     cmd/dispatch-seed's writeAsks (write_items.go), gives the ask its first. docs'
//     issueRestore.moveRows (decision_restore.go) moves one of an issue's asks to that issue's
//     spec, from the issue's decisions document (refs.DecisionsDocumentOf) or from the spec
//     itself: documents of one issue, whose project is the issue's (api's artifact upload reads
//     it from the issue, and createIssueFrom writes the spec in the issue's project).
//   - No write sets it back to null: moveRows' update is the one write of it after the insert,
//     and the removal of a document clears no key to it (artifact_removal.go, which refuses to
//     remove a document an ask names), so an ask with no block now had none at any cut.
//   - No write changes a document's project_key (the header of migration 20261109120000).
const searchAsOfAskBlockProject = `(select present_block.project_key from public.artifacts present_block where present_block.id = k.block_artifact_id)`

// searchAsOfProjects is the projects at the cut, the key of each, read once for the statement as
// the member meaning_projects of its WITH list, which the tests of the comment and document arms
// join for a window's document's project in place of the projects shadow. The shadow is
// public.projects narrowed to the projects created at or before the cut, and each column it reads
// from events is a scalar subquery of its select list, which a read of the key alone drops. Joined
// in each test, the shadow was planned as a Seq Scan of projects for each window the test checked:
// at a search's cut on production, 3,922 blocks of the comment arm, 24 rows for each window, and
// 2,000 of the document arm, where the same arms at the present read projects_pkey's index alone,
// in 2 blocks. MATERIALIZED reads the shadow once, and each test reads the member's rows, which
// are no table's blocks. The member holds the shadow's keys, so each test keeps and carries what
// it did. A statement whose kinds leave out both arms reads the member nowhere, and PostgreSQL
// plans no member that the statement does not read.
const searchAsOfProjects = `meaning_projects as materialized (select p.key from projects p),
`

// searchAsOfIssueStatus is the status at the cut of the issue whose present row the alias present
// names: the present row's where asof.IssueUnchangedAfter holds of it, else the issues shadow's,
// which is null for an issue the shadow does not hold at the cut, as searchAsOfRowThen gives it;
// null for no issue. The tests of the document, comment, ask and message arms compare it with the
// status filter (searchRowFilters), which reads it only where q.status_filter is not empty, so the
// test of a search that narrows by no status reads no issue at the cut.
func searchAsOfIssueStatus(present, cut string) string {
	return `(case when ` + asof.IssueUnchangedAfter(present, cut) + ` then ` + present + `.status
                   else (select x.status from issues x where x.key = ` + present + `.key) end)`
}

// searchAsOfKeptIssues is the candidates of the document, comment, ask or message arm at the cut,
// meaning_<arm>_candidates: the windows walk keeps (searchAsOfWindows, searchAsOfPostWindows),
// each with its issue as it stood at the cut, read once for each distinct issue of those windows
// and not by the test of each window or each post. columns are the candidates' columns read off a
// kept window (w); the issue's title, status and updated_at come from that read, and a window of no
// issue, or of an issue the shadow does not hold at the cut, takes its item's created_at (kept) as
// its updated_at, as the test's coalesce gave it before. The message arm hands this read no window
// of an issue that does not exist at the cut: its existence test is in its walk's test of each
// window, after the lookup in its item map and before the limit (searchAsOfPostWindows,
// searchAsOfEntryIssueAtCut), and it drops such a window there as main's inner join of the issue
// at the cut dropped it. That test holds exactly where this read finds the issue a row, so each
// window the message arm keeps takes its issue's updated_at, as the message arm's projection
// always has: its kept carries no created_at. The ask arm keeps a window of an ask whose issue
// does not exist at the cut, as main's left join did (in a search that names a project, only where
// the ask's document is of that project: searchAsOfAskWindowProject), and such a window takes the
// ask's created_at.
//
// Only filters that need an issue read it during the test: the status filter reads the status at
// the cut (searchAsOfIssueStatus), the project filters of the comment, ask and message arms read
// the immutable project_key from the issue's present row (searchAsOfIssueProject), and the ask and
// message arms test whether each window's issue exists at the cut (searchAsOfPostWindows). The
// title, status and updated_at shown by a hit are read after the walk, once per distinct issue. An
// issue unchanged after the cut uses its present row; every other issue uses the shadow.
//
// The walk and the issues are each a MATERIALIZED member of the CTE's own WITH list: the issues
// read the walk a second time, and an issues member that PostgreSQL inlined into its join with
// the walk could be planned as an inner side run again for each kept window. They are members of
// the candidates' own list, not the statement's, so their plans are under the arm's, where a
// reading of the arm's plan (TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent) counts them.
//
// On production most windows these arms keep belong to an issue whose updated_at is after the cut
// (at a search's cut, 720 of the 759 windows of the comment arm whose test read an issue, and 808
// of the document arm's 819), many of them share an issue, and each read of an issue at the cut,
// from the issues shadow, costs about 22 to 28 blocks. The ask and message arms test every post of
// their scope before their walk (searchAsOfPostWindows), and production holds 10,388 asks and
// 29,642 messages (asOfProductionCounts): a read of each post's issue at the cut in that test would
// be one for each post, where a test of each window read one for each window the walk reached
// before its limit, about 1,000. So their test of whether an issue exists at the cut is a test of
// each window, and it reads no shadow of an issue: a probe of events_issue_state, and of the
// issue's present row where that finds no whole-issue event (asof.IssueAtCut).
func searchAsOfKeptIssues(arm, cut, columns, walk string) string {
	walked, issues := "meaning_"+arm+"_walk", "meaning_"+arm+"_issues"
	return `meaning_` + arm + `_candidates as (
  with ` + walked + ` as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from ` + walk + `
  ),
  ` + issues + ` as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from ` + walked + ` w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue` +
		searchAsOfRowThen("issues", "present_issue", "i", "key", asof.IssueUnchangedAfter("present_issue", cut),
			"key", "title", "status", "updated_at") + `
  )
  select ` + columns + `, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from ` + walked + ` w
    left join ` + issues + ` i on i.key = w.kept->>'issue_key'
)`
}

// searchAsOfRowThen is the joins that give a meaning arm's read at the cut a row under the alias
// as, after the read of that row's present row (public.<table>) under the alias present by its
// key. The first joins unchanged once for the present row, under the alias <as>_unchanged: the
// kind's asof test that no input the shadow reads changed after the cut. The second gives the
// row's columns: the present row's where the test holds, and the shadow's at the cut (table,
// which the store binds to its shadow) where it does not, and no row, which the cross join then
// drops, where the shadow holds none. Each arm of its union is gated by the first join's column
// alone, which PostgreSQL holds as a one-time filter of that arm, so the shadow is read for a row
// that changed after the cut and for no other; OFFSET 0 keeps the first join a subquery of its
// own, so the test is not pulled up into both arms and made twice. The issue arm's test reads its
// issue so; every other arm reads its issue after its walk (searchAsOfKeptIssues), once per
// distinct issue, and that function's own left join gives a window of no issue a null issue.
// For an issue, with asof.IssueUnchangedAfter as unchanged, these joins give a row exactly where
// asof.IssueAtCut holds of its key: the test the ask and message arms make of each window in
// place of reading the issue (searchAsOfPostWindows).
// Every comparison the arm makes with the present row is made either way; only where the row's
// columns come from moves.
//
// columns are the columns the arm reads of the row. Where the test holds, each of them is the same
// in the present row as in the shadow:
//
//   - key, project_key and created_by of an issue: the row's own in the issues shadow, which no
//     write changes after the insert.
//   - an issue's title, status and updated_at: asof.IssueUnchangedAfter says why.
func searchAsOfRowThen(table, present, as, key, unchanged string, columns ...string) string {
	now := make([]string, len(columns))
	then := make([]string, len(columns))
	for index, column := range columns {
		now[index] = present + "." + column
		then[index] = "x." + column
	}
	alias := as + "_unchanged"
	held := alias + ".unchanged"
	return `
                cross join lateral (select ` + unchanged + ` as unchanged offset 0) ` + alias + `
                cross join lateral (
                  select ` + strings.Join(now, ", ") + ` where ` + held + `
                  union all
                  select ` + strings.Join(then, ", ") + ` from ` + table + ` x where x.` + key + ` = ` + present + `.` + key + ` and not ` + held + `
                ) ` + as
}

// searchAsOfVersionThen is the lateral select that gives a meaning arm's test at the cut, a
// timestamptz literal, the body of the version that the post aliased post of kind had at the cut
// in the keyword table, under the alias v, whether the post changed after the cut or not
// (searchAsOfVersionAt). The test compares that body with the present text, so a window whose
// post's text changed after the cut with no event, which the post's asof test, a read of its
// events, does not see, is not taken.
func searchAsOfVersionThen(kind, post, cut string) string {
	return searchAsOfVersionAt(kind, post+".id::text", "n.body", cut)
}

// searchAsOfVersionAt is the lateral select of columns, over the alias n, of the version in the
// keyword table that the item of kind whose id the text expression id gives had at the cut, a
// timestamptz literal, under the alias v: a post's body (searchAsOfVersionThen), and an issue's
// title with its primary document and that document's version (the issue arm's test).
//
// It reads that version by one probe of search_text_versions_item_start: the item's versions that
// started at or before the cut, the one of the highest event_seq first. That is the version at the
// cut as store.TextVersions.SQL defines it, the version that started at or before the cut with no
// later version, in seq order, that did; the table's key, (kind, id, event_seq), leaves one such
// version at most. It is read by the seq and never by started_at: two edits whose transactions
// overlap commit in seq order, and the later of them can have started first.
func searchAsOfVersionAt(kind, id, columns, cut string) string {
	return `lateral (
                  select ` + columns + ` from public.search_text_versions n
                   where n.kind = '` + kind + `' and n.id = ` + id + ` and n.started_at <= ` + cut + `
                   order by n.event_seq desc limit 1
                ) v`
}

// searchAskBlocksMovedStatement reads, of the asks whose ids $1 holds (uuid[]), the id of each
// ask whose typed block at the cut (the asks shadow) is in a document whose newest version at the
// cut (the artifact_versions shadow) is not its present newest version (public.artifact_versions).
// The graph indexes each document's newest version, so the graph now holds the nodes of the
// document at the cut for every other ask's block.
const searchAskBlocksMovedStatement = `select k.id::text from asks k
	where k.id = any($1::uuid[]) and k.block_artifact_id is not null and k.block_id is not null
	  and (select max(n.number) from artifact_versions n where n.artifact_id = k.block_artifact_id)
	      is distinct from (select max(p.number) from public.artifact_versions p where p.artifact_id = k.block_artifact_id)`

// searchAsksAtTheCut names what a search at a cut leaves out of each ask hit of results, from one
// reading of the hits' asks:
//   - the href, where the ask's typed block is in a document that changed after the cut
//     (searchAskBlocksMovedStatement), with reason G. Such a hit's href links the block only while
//     the block is a node of the reference graph (askBlockNodeSQL), and the graph is the graph
//     now, which no record holds at the cut for that document. Every other ask hit's link is the
//     one the graph gave at the cut.
//   - the snippet, and its tree where the answer carries display trees (trees), where the ask's
//     wording at the cut no record gives (reason E, asof.AsksWordingUnknownStatement). The snippet
//     is cut from the ask as the asks shadow gives it at the cut (searchAsOfTexts), whose wording
//     is that of the ask's newest state event at the cut, and a restore changed that wording with
//     no event at a time no record gives. The keyword arm finds such an ask by that wording. The
//     meaning arm keeps an ask's window only where the ask's text at the cut is its present text
//     (searchAsOfPostWindows("ask_part", ...), v.body = k.question || ' ' ||
//     ask_search_suffix(...)), so it skips an ask whose present wording is the one a restore gave
//     back. The snippet is left out whichever arm found the hit.
//
// A request at no cut leaves out nothing and sends no statement.
func (s *server) searchAsksAtTheCut(ctx context.Context, results []model.SearchResult, trees bool) error {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	var asks []string
	for _, result := range results {
		if result.Kind == "ask" {
			asks = append(asks, result.ID)
		}
	}
	if len(asks) == 0 {
		return nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, searchAskBlocksMovedStatement, asks)
	if err != nil {
		return fmt.Errorf("read which asks' block documents changed after the cut: %w", err)
	}
	moved, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read which asks' block documents changed after the cut: %w", err)
	}
	wordingUnknown, err := s.idsReadAtTheCut(ctx, asof.AsksWordingUnknownStatement, asks, cut)
	if err != nil {
		return fmt.Errorf("read which asks of a search have no wording at the cut: %w", err)
	}
	for index, result := range results {
		if result.Kind != "ask" {
			continue
		}
		place := "/results/" + strconv.Itoa(index)
		if slices.Contains(moved, result.ID) {
			leaveOut(ctx, place+"/href")
		}
		if wordingUnknown[result.ID] {
			leaveOut(ctx, place+"/snippet")
			if trees {
				leaveOut(ctx, place+"/snippet_tree")
			}
		}
	}
	return nil
}

// writeSearchNotFilled refuses a search at a cut that the keyword table's fill has not reached
// (decision 7): 409 AS_OF_SEARCH_NOT_FILLED, which names the time the fill reached in its message
// and in Dispatch-As-Of-Filled-Through, and no result. A fill that has reached no time names
// none.
func writeSearchNotFilled(w http.ResponseWriter, r *http.Request, cut asof.Cut, refusal *store.TextVersionsNotReachedError) {
	if !refusal.Reached {
		writeError(w, r, apicode.AsOfSearchNotFilled,
			"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached no time yet; search again later")
		return
	}
	reach := asof.CutAt(refusal.Reach).String()
	w.Header().Set(contracts.DispatchAsOfFilledThroughHeader, reach)
	writeError(w, r, apicode.AsOfSearchNotFilled,
		"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached "+reach+
			" only; search at "+reach+" or before, or search again later")
}
