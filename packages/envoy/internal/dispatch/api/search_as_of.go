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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// A search at a past time, the cut, runs statements of its own.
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
//   - The document keyword arm reads each document's newest version at the cut, and leaves out a
//     document its delete marked at the cut (searchAsOfDocumentLegs).
//   - The issue arms read the issues shadow, and every row filter reads the state at the cut.
//   - The issue, ask and message meaning arms keep a window only when its item did not change
//     after the cut, and only a window embedded at or before the cut (searchAsOfMeaningBody,
//     meaningItemArm.cut). Documents and comments have no meaning arm at a cut: their keyword arms
//     alone find them (searchMeaningUnindexedKinds), and no window of theirs ranks a hit. Each arm
//     reads the meaning_vectors partitions of the projects the search reads, as items of the
//     search's meaning queue (searchAsOfMeaningItems) or held inline, each read exactly, and a
//     search of one project, once the embeddings project_key fill is done
//     (searchAsOfMeaningScopedQuery), tests that project's posts alone in its ask and message arms
//     (searchAsOfAsksOfProject, searchAsOfMessagesOfProject). Posts use
//     their immutable present columns; mutable filter columns and the fields a hit shows come from
//     the shadows when needed. Issues use their present rows where unchanged at the cut
//     (searchAsOfIssueThen). Each window carries what the arm projects of it. The ask and message
//     arms read the issue of the windows they keep as it stood at the cut after their walk, once
//     for each distinct issue (searchAsOfKeptIssues), and test each post once for all its windows
//     (searchAsOfItemMap).
//   - Each hit's snippet comes from the text of its item at the cut (searchAsOfTexts).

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
// issues. Two plain runs of a statement that joins each match to its post's shadow and its
// issue's took 31.1 s and 7.7 s: its comments shadow probed events_comment_state 38,588 times
// (7.0 s in the first run, 0.5 s in the second), and its issues shadow read events_issue_state
// and events_issue_activity 38,381 times for the comments alone (about 3.8 s and 1.5 s). This
// statement reads the issues shadow for 8,695 issues, and a post's shadow only where a filter or
// the page needs a column a write changes: its edited_at inside the updated_since filter
// (searchAsOfWrittenSince), an ask's typed block inside the project filter when its issue does
// not decide it (searchAsOfAskProject), and the columns a hit shows (searchAsOfShown). Two
// EXPLAIN (ANALYZE, BUFFERS) runs of each statement, back to back on that copy, took 37.3 s and
// 31.2 s for the statement that joins each match to its post's shadow and its issue's, whose
// second run still read 215,231 blocks from outside shared_buffers, and 20.3 s and 3.3 s for
// this one. Of this statement's 20.3 s, text_matched took 7.3 s, text_posts 6.5 s and text_issues
// 4.8 s; of its 3.3 s, 0.8 s, 0.9 s and 0.4 s.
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
//     filter keeps, by the version's own project_key, of a project the caller may read now
//     (searchReadable over that column), and that names no post a delete has marked, an anti-join
//     on the index of the deleted posts (migrations 20261124162630_comments_deleted and
//     20261124162631_messages_deleted), so no row of a post that stands is read. Its id is a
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
   where v.kind = '` + kind + `' and ` + searchOneProject.ofReadable("v.project_key") + `
     and ` + matched + ` is not null`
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

// searchAsOfKeywordLegs is the keyword legs over each kind's own search column
// (searchColumnKeywordLegs, the tests' oracle of them) at the cut, a timestamptz literal: the same
// arms, filters and rank (searchKeywordRank), over the version of each item at the cut that the
// query matches (text_matched, searchAsOfVersions, which carries each match's rank as r) in place
// of the item's search column. The issue arm joins the issues shadow by the version's id. The
// comment, ask and message arms read text_posts and text_issues: what ranks a row, scores it and
// orders the page (own, r, updated_at and id) and what the filters read comes from there. They are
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
   where v.kind = 'issue' and not (i.key = any(q.own_keys)) and ` + searchOneProject.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince) + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ` + rank + `
    from q, unnest(q.own_keys) as named(key), issues i, text_versions v
   where i.key = named.key and v.kind = 'issue' and v.id = i.key and ` + searchOneProject.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince)
	legs := joinKeywordSearchArms(kinds, [...]string{issue, "\n" + searchAsOfDocumentLegs(cut), posts[0], posts[1], posts[2]})
	if ranksFirst && kinds&asOfPostKinds != asOfPostKinds {
		legs = "select * from (" + legs + ") kept\n  union all\n" + searchAsOfBoundedTail
	}
	return legs
}

// searchAsOfCommentArm, searchAsOfAskArm and searchAsOfMessageArm are each post kind's arm at the
// cut up to its last join: the columns of the kind's arm in searchBM25Legs, read from text_posts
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
// the cut from text_issues, narrowed by the project and the three filters as the oracle's arms
// narrow (searchColumnKeywordLegs), the date by the post's written time at the cut
// (searchAsOfPostRowFilters).
var searchAsOfPostArms = [...]string{
	"\n" + searchAsOfCommentArm + `, q
   where c.kind = 'comment' and ` + searchOneProject.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		searchAsOfPostRowFilters("i.status", "c", searchAsOfEditedAt("comments", "c.id")),
	"\n" + searchAsOfAskArm + `, q
   where k.kind = 'ask' and ($2 = '' or ` + searchAsOfAskProject + ` = $2) and ` +
		searchAsOfOwnedReadable("(k.issue_key is not null or "+searchAsOfAskDocumentProject+" is not null)", searchAsOfAskProject, searchAsOfAskDocumentSession) +
		searchAsOfPostRowFilters("i.status", "k", searchAsOfEditedAt("asks", "k.id")),
	"\n" + searchAsOfMessageArm + `, q
   where m.kind = 'message' and ` + searchOneProject.ofReadable("i.project_key") +
		searchAsOfPostRowFilters("i.status", "m", searchAsOfEditedAt("messages", "m.id")),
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

// searchAsOfEditedAt is the edited_at at the cut of the post whose id the expression id gives (a
// column of a row of text_posts or of the post's present table, or a post window's item), read
// from table's shadow (comments, asks or messages) by that id. It is the one column the row
// filters read of a post that a write changes.
func searchAsOfEditedAt(table, id string) string {
	return "(select x.edited_at from " + table + " x where x.id = " + id + ")"
}

// searchAsOfWrittenSince is the updated_since filter at the cut of the post whose edited_at at the
// cut the expression edited gives, and whose created_at the expression created gives: the column
// of its present row, which no write changes after the insert, or the created_at a post window's
// map entry carries (searchAsOfEntryCreatedAt). It keeps the post where coalesce(edited, created)
// >= q.updated_since, the time its text was last written at the cut, as searchWrittenFilter keeps
// a row by its written time.
//
// It reads edited only for a post created before q.updated_since. An edit is never earlier than
// its post's creation, so a post created at or after q.updated_since passes whatever its
// edited_at:
//
//   - A post's created_at is its creating transaction's time at the insert, or, for a row a seed
//     writes, the seed's own value, earlier than any edited_at the seed gives that row.
//   - Each write of edited_at sets it to its own transaction's time, on a row it locks or reads
//     first, so on a post whose insert has committed. A request names the post it edits by the
//     id the insert gave it, fresh at the insert; a system message, whose id the server chose, no
//     request edits. So an edit's request, and its transaction, begins after the insert has
//     committed.
//   - The shadows read a post's edited_at from its newest state payload at the cut, which carries
//     the edited_at its write read back from the row, or none.
//
// The test is a case, whose order PostgreSQL keeps: it reads edited, and so a shadow, only in its
// else. An or, whose operands the planner may reorder, would not hold that. The created_at test is
// the start of the window alone. No statement at a cut reads updated_to (searchUntil), and the
// argument does not hold for the end: a post created before updated_to and edited at or after it
// was last written after the window.
func searchAsOfWrittenSince(edited, created string) string {
	return `
     and (case when q.updated_since is null or ` + created + ` >= q.updated_since then true
               else coalesce(` + edited + `, ` + created + `) >= q.updated_since end)`
}

// searchAsOfPostRowFilters is searchRowFilters at the cut for the post aliased post, whose issue's
// status at the cut the expression status gives, and whose edited_at at the cut the expression
// edited gives: the status and author filters, and the updated_since filter over the post's
// written time at the cut (searchAsOfWrittenSince) in place of searchWrittenFilter.
func searchAsOfPostRowFilters(status, post, edited string) string {
	return searchStatusFilter(status) + searchAuthorFilter(post+".author") + searchAsOfWrittenSince(edited, post+".created_at")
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

// searchAsOfAskDocumentSession is the session whose conversation file the document of the ask
// aliased k is at the cut, read as searchAsOfAskDocumentProject reads its project: null for a
// document of a project and for an ask on no document. It is read for an ask of no project alone
// (searchAsOfOwnedReadable), and no write moves a document between a project and a session.
const searchAsOfAskDocumentSession = `(
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))`

// searchAsOfDocumentLegs is the document arm over document_search (searchColumnDocumentKeywordLeg,
// the tests' oracle of it) at the cut, a timestamptz literal: each document's newest version at
// the cut, the newest artifact_versions row with markdown whose insert began at or before the cut
// (the shadow). document_search holds each document's present newest version with markdown, and
// its created_at is that version's: trigger 20261101182454 and store.FillDocumentSearch both copy
// it from the version, and the release fill gives every document with markdown its row before the
// server serves. So a document's newest version at the cut is its present newest one exactly when
// that row's created_at is at or before the cut, and the two arms split the documents on it:
//
//   - At or before the cut: the row's own version, matched through document_search's GIN index.
//   - After the cut: the newest version at the cut that holds document text (versions.IsDocument),
//     read through artifact_versions_artifact_id_number_key, its own search vector tested
//     (versions.SearchOf), which no index holds.
//
// Each arm compares the row's created_at with the cut in place of reading the document's newest
// version at the cut to compare numbers: the second arm read it for every document, 43,910 probes
// of artifact_versions_artifact_id_number_key and 1.6 s of the first run of the keyword-only
// statement for `issue` at the newest event of a copy of production's event log, to find the
// documents whose newest version came later, of which that cut has none. Both arms carry the
// oracle arm's columns, filters and rank, and its rule for a document its delete marked, read as
// of the cut: artifact_deletions is the shadow there, whose deleted_at is the mark the document
// held at the cut (asof.artifactDeletionsShadow), so a document deleted after the cut is found and
// one deleted at the cut is not.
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
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") + ` and v.created_at <= ` + cut +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince) + `
  union all
` + columns + `
    from document_search d
    join artifacts a on a.id = d.artifact_id
    cross join lateral (select n.number, n.created_at, ` + versions.SearchOf("n") + ` as search from artifact_versions n
                         where n.artifact_id = a.id and ` + versions.IsDocument("n") + `
                         order by n.number desc limit 1) v
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and d.created_at > ` + cut + ` and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince)
}

// searchAsOfTexts is the page's texts at a cut (searchPageAndTailReading): a document hit's
// newest version at the cut (the artifact_versions shadow, its text read through versions.TextOf);
// an ask hit's text as the present reads it (askSearchTextOf), over the ask as the asks shadow
// gives it at the cut, whose answer is the one its newest state event at the cut carries, so an
// ask resolved at the cut shows no answer, as the present shows none for an ask resolved now; and
// every other hit's version in the keyword table at the cut, the text its arm matched. The
// keyword table's version of an ask holds the answer of the event that wrote it, and a resolution
// writes no version, so that version shows the answer of an ask resolved after it was answered. It
// is a var, not a const, because askSearchTextOf builds it, as it builds searchPresentTexts.
var searchAsOfTexts = `  -- At a cut, each hit's text as it stood at the cut: a document's newest version at the cut, an
  -- ask's text from the asks shadow, as the present reads it, and every other kind's version in
  -- the keyword table, which its arm matched.
  left join lateral (
    select case r.kind
      when 'document' then (select ` + versions.TextOf("v") + ` from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1)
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

// searchAsOfQuery is searchQueryBody's keyword statement at the cut of versions: the same parameters, the acting
// credential at searchSeenParam among them, over the keyword legs at the cut
// (searchAsOfKeywordLegs), their texts (searchAsOfTexts) and the page that reads what a hit shows
// (searchAsOfShown). Which nodes the acting person may see is read as it stands now
// (refs.VisibleKind and refs.VisibleEnd over graph_nodes, which keeps no history), and so is
// which projects the caller may read (q.viewer, resolved with no cut; searchReadable in every
// arm), so a past-time search answers no node the reader may not see today and no item of a
// project the caller may not read today. ranksFirst is whether the search ranks each
// post kind first (searchParameters.ranksFirstAtACut), which chooses how the post arms read their
// posts (searchAsOfVersions): a statement built with ranksFirst true applies none of the three
// filters to its posts, so it serves only a search that narrows by none of them.
func searchAsOfQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds) string {
	return searchAsOfKeywordQuery(versions, ranksFirst, kinds, false)
}

// searchAsOfKeywordQuery is searchAsOfQuery with q inlined where inline holds, which a full
// document or comment search at a cut asks for (searchParameters.wordsAloneAtACut): materialized,
// q hides the query's words from the planner, which then expects a few document matches and probes
// artifacts once for each match. Other keyword searches keep their plans.
func searchAsOfKeywordQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds, inline bool) string {
	return searchQOpener(9, inline) + searchAsOfVersions(versions, ranksFirst, searchSeenParam, kinds) +
		searchQueryBodyReading(searchAsOfKeywordLegs(searchAsOfLiteral(versions), ranksFirst, kinds.candidateKinds()), searchFusedSQL, kinds.exclusion(), searchAsOfTexts, searchAsOfShown, searchSeenParam)
}

// searchAsOfMeaningQuery is searchQueryMeaningBody's meaning statement at the cut of versions: the
// same nineteen parameters, then the vector arms' reach (searchAsOfVectorsFirst), over
// searchAsOfMeaningBody. Each meaning arm joins its owner and narrows by the project and the three
// filters inside its candidate limit, as the joined shape does (meaningOneProjectJoined), which
// answers for every row whether or not the fill of embeddings.project_key labelled it, and reads
// the projects the reach gives it. ranksFirst chooses its keyword legs' reading of the posts, as it
// does searchAsOfQuery's, and labelled whether the vector arms' exact read takes the rows labelled
// with a project alone, once the project_key fill has recorded itself done (meaningVectorParams).
// It is the statement of a search at a cut that names no project, or that names one before the
// fill is done (meaningStatementAtACut).
func searchAsOfMeaningQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds, labelled bool) string {
	return searchAsOfMeaningQueryWalking(versions, ranksFirst, meaningEveryProject, kinds, labelled)
}

// searchAsOfMeaningScopedQuery is searchAsOfMeaningQuery for a search of the one project $2 names,
// once the fill has labelled every window (meaningStatementAtACut): the reach reads that project
// alone, and the item maps of the ask and message arms hold its posts alone
// (searchAsOfAsksOfProject, searchAsOfMessagesOfProject). Each arm's test keeps its project
// predicate on the owner it joins, as searchAsOfMeaningQuery's does, so both statements keep the
// same windows in the same order but those of one shape of ask, which searchAsOfMeaningQuery keeps
// and this one does not (searchAsOfAskWindowProject).
func searchAsOfMeaningScopedQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds) string {
	return searchAsOfMeaningQueryWalking(versions, ranksFirst, meaningOneProject, kinds, true)
}

// searchAsOfMeaningQueryWalking is searchAsOfMeaningQuery with each arm's tests of scope:
// meaningEveryProject for every project's posts, meaningOneProject for those of the project $2
// names.
func searchAsOfMeaningQueryWalking(versions store.TextVersions, ranksFirst bool, scope meaningProjectScope, kinds searchKinds, labelled bool) string {
	return searchQOpener(12, true) + searchAsOfVersions(versions, ranksFirst, searchMeaningSeenParam, kinds) +
		searchAsOfMeaningBody(searchAsOfLiteral(versions), ranksFirst, scope, kinds.exclusion(), searchMeaningSeenParam, kinds.candidateKinds(), labelled)
}

// searchAsOfVectorsFirst is where a statement at a cut binds the vector arms' reach
// (meaningVectorParams): after searchMeaningQueryArguments' own, whose last three are the viewer
// after the acting credential at searchMeaningSeenParam and searchOriginLateral's two.
const searchAsOfVectorsFirst = searchMeaningSeenParam + 4

// searchAsOfMeaningBody is searchQueryMeaningBody at the cut, a timestamptz literal, over the issue,
// ask and message meaning arms alone: documents and comments have no meaning arm at a cut, and
// their keyword arms alone find them (searchMeaningUnindexedKinds). Each arm, held inline, reads
// every project of its reach exactly from embeddings (searchMeaningVectorArmAt,
// meaningVectorParams.cut), and measures each window it keeps by its full vector, as main does, so
// the search answers what it answered then; a search whose meaning queue ran reads its arms' rows
// instead (searchAsOfMeaningBoundQuery). It keeps a window only when its source row was embedded at
// or before the cut with the query's model identity ($11), since a window embedded later was
// pending at the cut (D1), and only when its item did not change after the cut. The item's version
// at the cut (text_versions) is compared with its present row, as text and version and never as
// vectors: an edit of case or punctuation alone keeps the vector, and the fill lags, so the time a
// version ended is no evidence.
//
//   - An issue: its title, and its primary document and that document's version, equal the
//     present title, the present primary document and its newest version.
//   - A message or an ask: its text equals the present text (an ask's question, a space and
//     ask_search_suffix of its options and answer), and a message has no present deleted_at.
//
// Each window's test runs once for the window inside each read, before its limit
// (searchAsOfWindowTest), so a limit counts only windows whose items pass every test, and the test
// carries the columns the arm projects, so projection reads no item again. The ask and message
// arms test each post once in an item map read once for the search (searchAsOfItemMap), and read
// their kept windows' issues after their reads, once per distinct issue (searchAsOfKeptIssues). An
// arm's project rule is its item's project at the cut, which its test reads, beside the reach's: it
// reads only the partitions of the projects the search reads, and the ask arm alone reads the
// windows of no project, of an ask of no project at the cut.
//
// Post tests compare their text version at the cut with their present text. Immutable post
// columns come from present rows, and edited_at is read only inside the updated_since filter
// (searchAsOfWrittenSince), from a shadow. The page reads ask documents and ask blocks from the
// shadows (searchAsOfShown); the ask's project filter reads its shadow only when its issue does not
// decide the project. A post's delete marks are always present values, as in store.TextVersions.SQL.
//
// The keyword legs are the ones at the cut (searchAsOfKeywordLegs, whose reading of the posts
// ranksFirst chooses), over every kind the search ranks, documents and comments among them; the
// snippets come from the texts at the cut (searchAsOfTexts) and the page reads what a hit shows
// (searchAsOfShown). seen is the parameter the acting credential is bound at: each window's test
// first tests its item against the set of the hidden nodes of its kind, read once for the search
// (searchAsOfHiddenItems), and not by refs.VisibleKind's probe of graph_nodes by its primary key for
// each window it tests (searchAsOfVisibleItem says why), so a node the acting person may not see
// takes no place in the cut. exclude is the kinds the search leaves out
// (searchKinds.exclusion), applied where the arms meet as searchQueryMeaningBody applies it.
func searchAsOfMeaningBody(cut string, ranksFirst bool, scope meaningProjectScope, exclude string, seen int, kinds searchKinds, labelled bool) string {
	vectors := meaningVectorParams{first: searchAsOfVectorsFirst, cut: cut, labelled: labelled}
	var written [len(searchIndexedKinds)]string
	for _, cutArm := range searchAsOfCutArms(cut, scope, seen) {
		present := cutArm.present
		written[present.search] = cutArm.prelude + searchMeaningVectorArmAt(cutArm.arm, searchSince, searchMeaningSeenParam,
			vectors.exact(present), vectors.noProject(), vectors)
	}
	arms := kinds | searchMeaningUnindexedKinds
	graphs := ""
	if arms.hasVectorArm() {
		graphs = meaningVectorGraphs(vectors)
	}
	return graphs + joinMeaningSearchArms(arms, written) +
		searchMeaningRankedPage(searchAsOfKeywordLegs(cut, ranksFirst, kinds), searchFusedSQL, exclude, searchAsOfTexts, searchAsOfShown, seen, arms)
}

// searchAsOfMeaningBoundQuery is searchAsOfMeaningQuery whose issue, ask and message arms the
// search ran as its meaning queue (meaningQueue, searchAsOfMeaningItems): the same nineteen
// parameters, then each of those arms' candidate statements' rows as jsonb, in
// searchMeaningVectorArms' order, read back under the arm's projection's name
// (searchAsOfVectorsFirst, meaningArmColumns). It reads no partition and builds no item map: each
// item ran its window tests at the cut on the search's snapshot. Its keyword legs and its page are
// searchAsOfMeaningQuery's. It reads none of the meaning leg's three ($9 to $11), which its arms
// read, so it names each parameter it reads nowhere in a CTE of its own (meaningArmsUnreadSQL) and
// answers those parameters, which the search binds null. They are the same at every cut, but the
// text holds its cut, so they are answered rather than kept by the text (searchMeaningPageUnread).
func searchAsOfMeaningBoundQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds) (statement string, unread []int) {
	cut := searchAsOfLiteral(versions)
	bound := ""
	for index, arm := range searchMeaningVectorArms {
		bound += arm.name + " as (\n  select * from jsonb_to_recordset(" + searchParam(searchAsOfVectorsFirst+index) + "::jsonb) as a(" + meaningArmColumns + ")\n),\n"
	}
	opener := searchQOpener(12, true) + searchAsOfVersions(versions, ranksFirst, searchMeaningSeenParam, kinds) + bound
	page := searchMeaningRankedPage(searchAsOfKeywordLegs(cut, ranksFirst, kinds.candidateKinds()), searchFusedSQL, kinds.exclusion(), searchAsOfTexts, searchAsOfShown,
		searchMeaningSeenParam, kinds.candidateKinds()|searchMeaningUnindexedKinds)
	unread = searchParamsUnread(opener+page, searchAsOfVectorsFirst+len(searchMeaningVectorArms)-1)
	if len(unread) == 0 {
		return opener + page, nil
	}
	return opener + strings.TrimSuffix(meaningArmsUnreadSQL(unread), "\n") + ",\n" + page, unread
}

// searchAsOfMeaningItems is the statement of each item kind (meaningItemArm.statement) for each
// issue, ask and message arm at the cut, a timestamptz literal, that kinds ranks, under the arm's
// tests of scope (searchAsOfCutArms), the arms' exact reads taking the rows labelled with no project
// until the project_key fill is done (labelled). Each item opens with q and the CTEs its arm's window
// test reads; the candidate statement opens with q alone.
func searchAsOfMeaningItems(cut string, scope meaningProjectScope, labelled bool, kinds searchKinds) map[*meaningVectorArmKind]*[meaningCandidatesItem + 1]meaningItemStatement {
	items := map[*meaningVectorArmKind]*[meaningCandidatesItem + 1]meaningItemStatement{}
	for _, cutArm := range searchAsOfCutArms(cut, scope, searchMeaningSeenParam) {
		if !cutArm.present.rankedIn(kinds) {
			continue
		}
		arm := meaningItemArm{arm: cutArm.arm, opener: searchQOpener(12, true), prelude: cutArm.prelude, window: searchSince,
			seen: searchMeaningSeenParam, cut: cut, labelled: labelled, projected: cutArm.present.name, columns: cutArm.columns}
		var statements [meaningCandidatesItem + 1]meaningItemStatement
		for kind := range statements {
			if meaningItemKind(kind) != meaningNoneItem || cutArm.arm.none != nil {
				statements[kind] = arm.statement(meaningItemKind(kind))
			}
		}
		items[cutArm.present] = &statements
	}
	return items
}

// searchAsOfItemRelations is every relation an item at a cut reads beside its arm's own
// (meaningVectorArmKind.relations) and the partitions: the keyword table's versions that its window
// test reads (searchAsOfVersionAt), the events the shadows of issues, asks and messages are read
// from, and the versions of the issue's primary document. The first helper locks them
// (meaningQueue.lockRelations). They are listed and not read off the statements, since only
// libpg_query could read them there, which this serving process does not load
// (store.meaningGraphIndexBuild says why); TestEveryWalkedSliceReadsItsKindsGraph holds every
// relation an item's plan scans to the lock list.
var searchAsOfItemRelations = []string{"artifact_versions", "events", "search_text_versions"}

// searchAsOfCutArm is one meaning arm at a cut: the arm of the present it stands for, the arm at the
// cut whose window test is its every test (searchAsOfArm), the CTEs that test reads (the hidden
// items and, for asks and messages, the item map), and the typed columns of its selection, which an
// item at the cut hands up as jsonb.
type searchAsOfCutArm struct {
	present *meaningVectorArmKind
	arm     *meaningVectorArmKind
	prelude string
	columns []meaningColumn
}

// searchAsOfCutArms is the issue, ask and message arms at the cut, a timestamptz literal, with the
// tests of scope (searchAsOfMeaningBody says what each tests), the acting credential at seen.
func searchAsOfCutArms(cut string, scope meaningProjectScope, seen int) [3]searchAsOfCutArm {
	project := meaningOneProjectJoined.candidateProject
	issueThen := searchAsOfIssueThen(cut, "key", "project_key", "title", "status", "created_by", "updated_at")
	// The test applies every row filter before it reads the issue's version at the cut, its
	// primary document and that document's newest version. issue_row is a MATERIALIZED member
	// inside the test: it reads the issue at the cut and applies the project, status, author
	// and updated_since filters on its own, once for each window. The version lateral depends on
	// the row issue_row keeps, so no plan reads a version for a window those filters drop. The
	// text and primary-document comparisons follow the version read, using the present title
	// carried by issue_row.
	issue := searchAsOfCutArm{present: meaningVectorIssueArm, prelude: searchAsOfHiddenItems("meaning_issue_hidden", "issue", seen),
		columns: []meaningColumn{{"issue_key", "text"}, {"id", "text"}, {"issue_title", "text"}, {"issue_status", "text"}, {"updated_at", "timestamptz"}}}
	issue.arm = searchAsOfArm(meaningVectorIssueArm, "meaning_issue_cut",
		`t.item as issue_key, t.item as id, t.kept->>'title' as issue_title, t.kept->>'status' as issue_status,
         (t.kept->>'updated_at')::timestamptz as updated_at`,
		searchAsOfWindowTest(`e.id`, `e.id not in (select h.id from meaning_issue_hidden h)`,
			`jsonb_build_object('title', i.title, 'status', i.status, 'updated_at', i.updated_at)`, `
                from (
                  with issue_row as materialized (
                    select i.key, i.title, i.status, i.updated_at, present_issue.title as present_title
                      from public.issues present_issue`+issueThen+`, q
                     where present_issue.key = e.id`+
				project("i.project_key")+" and "+searchReadable("i.project_key")+searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince)+`
                  )
                  select * from issue_row
                ) i
                join `+searchAsOfVersionAt("issue", "i.key", "n.body, n.spec_artifact_id, n.spec_version", cut)+` on v.body = i.present_title
                left join public.artifacts present_spec on present_spec.issue_key = i.key and present_spec.is_primary
               where v.spec_artifact_id is not distinct from present_spec.id
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)`),
		// The arm keeps the depth ($7) of its nearest issues: each issue has one window, so the page
		// ranks the issues the walk's whole limit would rank, and total and reachable count no issue
		// past the depth.
		`meaning_issue_candidates as (
  select * from meaning_issue_cut_candidates order by distance limit $7
),
`+searchMeaningIssueProjection, "", searchAsOfIssueProject("t.item"))
	askProject := " and " + searchAsOfAsksOfEveryProject
	messageProject := project(searchAsOfIssueProject("m.issue_key"))
	if scope == meaningOneProject {
		askProject, messageProject = " and "+searchAsOfAsksOfProject, " and "+searchAsOfMessagesOfProject
	}
	const postSelection = `e.id as window_id, e.covers, t.item, t.kept`
	postColumns := []meaningColumn{{"window_id", "text"}, {"covers", "text[]"}, {"item", "uuid"}, {"kept", "jsonb"}}
	ask := searchAsOfCutArm{present: meaningVectorAskArm, columns: postColumns,
		prelude: searchAsOfHiddenItems("meaning_ask_hidden", "ask", seen) + searchAsOfItemMap("meaning_ask_items", "k.id",
			`jsonb_build_object('issue_key', k.issue_key, 'created_at', k.created_at, 'project_key', v.project_key)`, `
    from public.asks k
    join `+searchAsOfVersionThen("ask", "k", cut)+`
      on v.body = k.question || ' ' || ask_search_suffix(k.options, k.answer), q
   where `+searchAsOfVisibleItem("ask", "k.id::text", seen)+askProject+" and "+searchAsOfOwnedReadable("(v.project_key is not null)", "v.project_key", searchAsOfAskSessionNow)+searchAuthorFilter("k.author")),
		arm: searchAsOfArm(meaningVectorAskArm, "meaning_ask_cut", postSelection,
			searchAsOfPostTest("meaning_ask_items", "meaning_ask_hidden", searchAsOfAskWindowProject(cut, scope)+searchAsOfPostFilters("asks", cut)),
			searchAsOfKeptIssues("ask", cut, `w.kept->>'issue_key' as issue_key, null::uuid as artifact_id, null::uuid as block_artifact_id,
         null::jsonb as anchor, w.item as id, null::text as block_id, w.window_id, w.covers,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name`)+`,
`+searchMeaningAskProjection, `(t.kept->>'project_key') is null`, `(t.kept->>'project_key')`)}
	message := searchAsOfCutArm{present: meaningVectorMessageArm, columns: postColumns,
		prelude: searchAsOfHiddenItems("meaning_message_hidden", "message", seen) + searchAsOfItemMap("meaning_message_items", "m.id",
			`jsonb_build_object('issue_key', m.issue_key, 'created_at', m.created_at)`, `
    from public.messages m
    join `+searchAsOfVersionThen("message", "m", cut)+` on v.body = m.body, q
   where m.deleted_at is null and m.created_at <= `+cut+`
     and `+searchAsOfVisibleItem("message", "m.id::text", seen)+messageProject+" and "+searchAsOfReadable("v.project_key")+searchAuthorFilter("m.author")),
		arm: searchAsOfArm(meaningVectorMessageArm, "meaning_message_cut", postSelection,
			searchAsOfPostTest("meaning_message_items", "meaning_message_hidden", searchAsOfEntryIssueAtCut(cut)+searchAsOfPostFilters("messages", cut)),
			searchAsOfKeptIssues("message", cut, `w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers`)+`,
`+searchMeaningMessageProjection, "", searchAsOfIssueProject(`(t.kept->>'issue_key')`))}
	return [...]searchAsOfCutArm{issue, ask, message}
}

// searchAsOfArm is one meaning arm at the cut: an arm kind of present's kind and graph whose owner,
// visibility, project and filter tests are all its window test (cutReads, which atCut reads), with
// present's walk-or-exact choice (exactWhenUnwalkable, exactWhenShort), and where none is not empty,
// reading the windows of no project that none tests. selection is over the window's source row e and
// its test t, projectAtCut the project of the window's item at the cut over the same
// (meaningVectorArmKind.projectAtCut), and projection follows the arm's candidates,
// <name>_candidates.
func searchAsOfArm(present *meaningVectorArmKind, name, selection, cutReads, projection, none, projectAtCut string) *meaningVectorArmKind {
	k := &meaningVectorArmKind{
		name: name, kind: present.kind, search: present.search, graph: present.graph,
		exactWhenUnwalkable: present.exactWhenUnwalkable, exactWhenShort: present.exactWhenShort,
		selection: selection, readable: "true",
		live:     func(string) string { return "true" },
		filters:  func(searchWindow) string { return "" },
		atCut:    func(string, string) string { return "t.kept is not null" },
		cutReads: cutReads, projection: projection, projectAtCut: projectAtCut,
	}
	if none != "" {
		k.none = &meaningVectorNoProjectRead{where: func(string) string { return none }}
	}
	return k
}

// searchAsOfHiddenItems is the CTE named name of the ids of the nodes of kind the acting person,
// bound at seen, may not see (searchAsOfHiddenNode), read once for the search: the set an arm at the
// cut tests each window's item against first (searchAsOfWindowTest). The walk writes the window
// test into each of its reads, the walk, its count and its exact reads, so the set is a CTE of its
// own and is read once however many of those reads run.
func searchAsOfHiddenItems(name, kind string, seen int) string {
	return name + ` as materialized (
  select item_node.id from graph_nodes item_node
   where ` + searchAsOfHiddenNode(kind, seen) + `
),
`
}

// searchAsOfWindowTest is a window's test at the cut, the lateral t over the window's source row e:
// item, an expression over e that gives the window's item's key, and kept, what check, the from
// list and where clause of a select over e, answers of kept for a window whose item passes, or
// null. visible, a test over e, comes first: a window it refuses takes no check. The check is a
// scalar subquery of the lateral's select list, so no plan reads the item side first and the
// windows again for each item, whatever the planner estimates of a join: an EXISTS would not hold
// that, since the planner turns an EXISTS of a where clause into a semi-join whose order is its own.
// LIMIT 1 holds the check to one row, which its keys already do. OFFSET 0 keeps the lateral a
// subquery of its own: without it the planner pulls the lateral up into each read, and runs the
// check once for each of kept's uses, the read's test of it and its select list.
func searchAsOfWindowTest(item, visible, kept, check string) string {
	return `
    cross join lateral (
      select ` + item + ` as item, case when ` + visible + ` then (select ` + kept + check + `
               limit 1) end as kept
      offset 0
    ) t`
}

// searchAsOfItemMap is the item map named name of the ask or message arm at the cut: each post that
// check selects, tested once for the search whatever the walk reaches, under its key, with kept, a
// jsonb object of what the arm's window test needs of it (searchAsOfPostTest): its issue's key and
// its created_at, and an ask's project at the cut, which the read of the windows of no project
// tests. It reads each post's present row, its version at the cut (one probe of
// search_text_versions, searchAsOfVersionAt), its visibility, project and author, so the window
// test holds only the tests that read the post's issue at the cut or its shadow.
//
// In a search of one project (meaningOneProject) the map holds that project's posts
// (searchAsOfAsksOfProject, searchAsOfMessagesOfProject); in every other search it holds every
// post of the projects the caller may read.
func searchAsOfItemMap(name, key, kept, check string) string {
	return name + ` as materialized (
  select jsonb_object_agg(` + key + `::text, ` + kept + `) as kept` + check + `
),
`
}

// searchAsOfPostTest is the window test of the ask or message arm at the cut (searchAsOfWindowTest):
// the window's post's entry in the item map named items, under the alias entry, passing where it is
// not null and held, a test over entry, the window and q, holds. The map is fetched by an
// uncorrelated scalar subquery, so an InitPlan holds its one object for every window instead of
// scanning even a one-row, spilled CTE again for every lookup; OFFSET 0 keeps the lookup a subquery
// of its own, so held and the window's kept read the one value it gives. The window's post's
// visibility, against the CTE named hidden (searchAsOfHiddenItems), comes first, so a window of a
// post the acting person may not see takes no lookup and no place.
//
// held is the tests of a window that read its post's issue at the cut or its post's shadow, in
// this order:
//
//   - The arm's test of the issue at the cut. The message arm's is that the message's issue
//     exists at the cut (searchAsOfEntryIssueAtCut), which reads the issue for each window,
//     whatever the filters. The ask arm's is that the ask is of the project $2 names at the cut
//     (searchAsOfAskWindowProject), which reads the issue only for an ask with an issue, in a
//     search that names a project.
//   - The status filter, over the status at the cut of the entry's issue (searchAsOfIssueStatus),
//     behind its test that the search narrows by a status (searchStatusFilter).
//   - The updated_since filter over the post's written time at the cut (searchAsOfWrittenSince),
//     behind its test that the search narrows by that date.
//
// The walk makes held for each window it tests whose entry the map holds, so each of those reads
// is made once for each window the walk reaches before its limit, and for no post the walk does not
// reach. Production holds 10,388 asks and 29,642 messages (asOfProductionCounts), where a walk
// reaches about 1,000 windows, and each read of an issue at the cut from the issues shadow costs
// about 22 to 28 blocks (searchAsOfKeptIssues).
//
// The message arm's test passes a window only where the read of its kept windows' issues
// (searchAsOfKeptIssues) gives the message's issue a row, so each window it keeps takes its
// issue's title, status and updated_at. Of a message the map keeps, an issue that read gives no
// row is a row with no whole-issue event whose updated_at is after the cut
// (asof.IssueUnchangedAfter names the writers that leave one). The ask arm can keep a window of
// such an issue, which takes its ask's created_at as its updated_at.
func searchAsOfPostTest(items, hidden, held string) string {
	return searchAsOfWindowTest(windowItemUUID, windowItemUUID+"::text not in (select h.id from "+hidden+" h)", "entry.kept", `
                from (select (select m.kept from `+items+` m) -> (`+windowItemUUID+`)::text as kept offset 0) entry, q
               where case when entry.kept is null then false else `+held+` end`)
}

// searchAsOfVisibleItem is the visibility test of a meaning arm at the cut over the node of kind
// whose id, as graph_nodes keys it, id names: id is not in the set of the nodes of kind the acting
// person may not see (searchAsOfHiddenNode), read once for the search as an uncorrelated hashed
// subplan. Each item map at the cut binds it (searchAsOfItemMap). Graph ids are non-null, so not in
// is true of every id the set does not hold, a node the store holds no row for among them, which
// refs.VisibleKind passes as visible. An id that is null names no item, and the arm's test drops
// its window either way.
//
// Each arm at the cut tests the visibility of its windows' items against such sets, each read
// once for the search, and not by the probe of graph_nodes by its primary key for each id that
// refs.VisibleKind makes (refs' visibleWhere): do not bind that probe in an arm at the cut. The
// probe reads about 4 blocks for each window tested, and an arm at the cut also tests windows
// whose items changed after the cut before dropping them. A set costs the hidden nodes of its
// kind once for the search, however many windows the arm tests.
func searchAsOfVisibleItem(kind, id string, seen int) string {
	return id + ` not in (
                   select item_node.id from graph_nodes item_node
                    where ` + searchAsOfHiddenNode(kind, seen) + `)`
}

// searchAsOfHiddenNode is the where clause of each set of hidden nodes at the cut
// (searchAsOfVisibleItem, searchAsOfHiddenItems): the graph_nodes row aliased item_node is of a
// node of kind the acting person, bound at seen, may not see. It keeps refs.VisibleKind's rule: it
// holds of the rows of kind for which refs.VisibleKindRow is false, the nodes VisibleKind refuses,
// and of no other.
//
// It reads the rows of graph_nodes_hidden of kind (migration 20261207023303). That index holds the
// nodes whose visibility is not 'project', and VisibleKind refuses a node only where its
// visibility is 'author' and the reader is not its author, so the index holds every row the clause
// can hold. The clause states the index's predicate through refs.MayBeRefusedRow, word for word,
// so the planner matches the index with no proof of its own; the conjunct changes no answer, since
// VisibleKindRow refuses no 'project' node.
// TestAMeaningSearchAtACutCountsNoWindowOfAnItemItsReaderMayNotSee holds each arm's reads of
// graph_nodes to that index.
func searchAsOfHiddenNode(kind string, seen int) string {
	return `item_node.kind = '` + kind + `' and ` + refs.MayBeRefusedRow(kind, "item_node") + `
                      and not ` + refs.VisibleKindRow(kind, "item_node", searchParam(seen))
}

// searchAsOfEntryIssue and searchAsOfEntryCreatedAt are the key of the issue and the created_at of
// the post whose map entry a post window looked up, under the alias entry (searchAsOfPostTest):
// the issue_key and the created_at that the ask and message arms' entries carry, the key null for
// an ask of no issue.
const (
	searchAsOfEntryIssue     = `(entry.kept->>'issue_key')`
	searchAsOfEntryCreatedAt = `(entry.kept->>'created_at')::timestamptz`
)

// searchAsOfEntryIssueAtCut is the test that the issue of a post window's map entry exists at the
// cut, a timestamptz literal: asof.IssueAtCut, which holds exactly where the read of the issue at
// the cut (searchAsOfIssueThen) gives it a row.
func searchAsOfEntryIssueAtCut(cut string) string {
	return asof.IssueAtCut(searchAsOfEntryIssue, cut)
}

// searchAsOfAskWindowProject is the ask arm's project test of a window (searchAsOfPostTest),
// in the statement of scope, at the cut, a timestamptz literal: the test that the window's ask is
// of the project $2 names at the cut. An ask's project at the cut is its issue's where that issue
// exists at the cut (searchAsOfEntryIssueAtCut), and else the project of its document at the cut
// (searchAsOfAskDocumentProject). The item map reads no issue at the cut, so this test decides
// the project for each window whose issue at the cut can change it: an ask with an issue, in a
// search that names a project. Such a window passes where its ask's issue exists at the cut and is
// of $2, or where it does not exist at the cut and the ask's document is of $2. An ask with an
// issue has no document of its own (asks_one_owner), so that document is its block's, and an ask
// with no block has none: its project reads null, and its window does not pass. An ask of no
// issue, and every ask of a search that names no project, pass as the map passed them.
//
// Each statement reads only the partitions of meaning_vectors that the reach gives it, for the
// projects its scope reads (meaningVectorReachAtACut): the partition of $2 alone in the statement
// of one project, and every project the caller may read in the statement of every project. An
// ask's copy lies in the partition of its present issue's project, else of the project of the
// document that holds its block (meaning_vectors_owner's ask_part arm, migration 20261212052520).
// No write changes an issue's project_key or an ask's
// issue_key (the header of 20261109120000, and project_scope.go), and the one write that moves an
// ask with an issue to another document, docs' issueRestore.moveRows (decision_restore.go), leaves
// the rule reading the same issue. So the copies of an ask whose issue is of another project and
// does not exist at the cut, with its block in a document of $2, though that ask is of $2 at the
// cut, lie outside $2's partition: the statement of every project reaches them, and the statement
// of one project, whose map leaves that ask out, does not. cmd/dispatch-seed writes block asks
// whose document is another project's (its planAsks and planDocuments, plan.go), and no route does
// (docs' createAskBlock takes the ask's issue from its block's document, lockArtifactOwner;
// moveRows moves an ask to its own issue's spec).
//
// In the statement of one project (meaningOneProject) the map keeps an ask with an issue only where
// that issue's present project is $2 (searchAsOfAsksOfProject), which is its project at every cut
// (searchAsOfIssueProject), so an ask whose issue exists at the cut passes here with no read of its
// project. The statement of every project (meaningEveryProject) serves a search that names a
// project before the embeddings project_key fill is done (meaningStatementAtACut). Its map keeps an
// ask with an issue whose block is in a document of $2 (searchAsOfAsksOfEveryProject), so here an
// ask whose issue exists at the cut passes only where that issue's present project is $2: one more
// read of an issue's present row for each window of such an ask that the walk tests, paid only by
// that statement, so only until the fill is done.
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
// project_key after its insert (searchAsOfIssueThen), so it is the issue's project at the cut too.
func searchAsOfIssueProject(key string) string {
	return "(select present_issue.project_key from public.issues present_issue where present_issue.key = " + key + ")"
}

// searchSeesEveryProject is whether the caller sees every project now. The uncorrelated
// subquery reads public.projects once for the statement, including at a cut.
var searchSeesEveryProject = `(select ` + access.EveryProjectClause(searchViewer) + `)`

// searchAsOfReadable is searchReadable of project behind the test that the caller sees every
// project (searchSeesEveryProject), for an arm at a cut whose project is an expression that reads a
// row to answer - an issue's present row, a document's, the asks shadow - over every post of an
// item map or every match of a kind: a case evaluates its else alone where its test fails, so a
// caller who sees every project, as a full member does while no project is private, pays no read
// for it. It is written as searchPlanNeutral writes searchReadable.
func searchAsOfReadable(project string) string {
	return searchPlanNeutral(`(case when ` + searchSeesEveryProject + ` then true else ` + searchReadable(project) + ` end)`)
}

// searchAsOfOwnedReadable is searchOwnedReadable at a cut for an ask whose project expression
// reads a row only where the caller cannot see every project. owned tests whether the ask has an
// owner of a project; a row of no project passes by its conversation's owner rule
// (access.OwnedRowClause) over session, read for such a row alone.
func searchAsOfOwnedReadable(owned, project, session string) string {
	return searchPlanNeutral(`(case when ` + owned + ` then ` + searchAsOfReadable(project) +
		` else ` + access.OwnedRowClause("null::text", session, searchViewer) + ` end)`)
}

// searchAsOfAskSessionNow is the session whose conversation file the ask whose present row the
// alias k names sits on, read from the present document by its primary key, as no write moves a
// document between a project and a session.
const searchAsOfAskSessionNow = `(select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))`

// searchAsOfProjectIssues is the key of each issue of the project $2 names, read from the issues'
// present rows, whose project_key no write changes (searchAsOfIssueProject).
const searchAsOfProjectIssues = `(select present_issue.key from public.issues present_issue where present_issue.project_key = $2)`

// searchAsOfAsksOfProject and searchAsOfMessagesOfProject are the project tests of the ask and
// message arms' item maps (searchAsOfItemMap) in the statement of one project
// (meaningOneProject), by the post's own columns, so each runs at the scan of the posts' table,
// and no post of another project reaches the test's read of its version at the cut. Each keeps a
// post on an issue of the project $2 names (searchAsOfProjectIssues), and the ask test also an ask
// of no issue whose document is of that project (searchAsOfAskDocumentProject), which the case
// reads for such an ask alone. searchAsOfAskWindowProject tests, for each window, the project at
// the cut of an ask whose issue does not exist at the cut.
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

// searchAsOfAsksOfEveryProject is the project test of the ask arm's item map in the statement of
// every project (meaningEveryProject), which a search that names a project
// runs before the embeddings project_key fill is done (meaningStatementAtACut). The map reads no
// issue at the cut, so it keeps every ask that can be of $2 at the cut (searchAsOfAskWindowProject
// states the rule): an ask of no issue whose document is of $2, an ask whose issue's present
// project is $2, and an ask with an issue whose block is in a document of $2 now
// (searchAsOfAskBlockProject). An ask with an issue has no document of its own but its block's
// (asks_one_owner), and its block's document now is of the project its block's document was of at
// the cut, so the map leaves out no ask that can be of $2. searchAsOfAskWindowProject decides, for
// each window, which of the last two the ask is.
//
// Of each ask of another project it reads one probe of issues_pkey for an ask with an issue, and
// its document's project at the cut for an ask of none, and beside that one probe of
// artifacts_pkey for each ask with an issue and a block, which reads no shadow. Only this statement
// pays the last, so only until the fill is done, and with $2 empty it reads nothing, opening with
// that test as searchAsOfAsksOfProject does.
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

// searchAsOfIssueStatus is the status at the cut of the issue whose present row the alias present
// names: the present row's where asof.IssueUnchangedAfter holds of it, else the issues shadow's,
// which is null for an issue the shadow does not hold at the cut, as searchAsOfIssueThen gives it;
// null for no issue.
func searchAsOfIssueStatus(present, cut string) string {
	return `(case when ` + asof.IssueUnchangedAfter(present, cut) + ` then ` + present + `.status
                   else (select x.status from issues x where x.key = ` + present + `.key) end)`
}

// searchAsOfIssueStatusOf is the status at the cut, a timestamptz literal, of the issue whose key
// the expression key gives, read through the issue's present row (searchAsOfIssueStatus).
func searchAsOfIssueStatusOf(key, cut string) string {
	return "(select " + searchAsOfIssueStatus("present_issue", cut) +
		" from public.issues present_issue where present_issue.key = " + key + ")"
}

// searchAsOfPostFilters is the status and updated_since filters of the held of the ask or the
// message arm, whose posts' table is table, at the cut, a timestamptz literal
// (searchAsOfPostTest).
func searchAsOfPostFilters(table, cut string) string {
	return searchStatusFilter(searchAsOfIssueStatusOf(searchAsOfEntryIssue, cut)) +
		searchAsOfWrittenSince(searchAsOfEditedAt(table, windowItemUUID), searchAsOfEntryCreatedAt)
}

// searchAsOfKeptIssues is meaning_<arm>_candidates, the candidates of the ask or message arm at the
// cut: the windows of meaning_<arm>_cut_candidates, what the arm's walk and exact reads keep
// (searchAsOfArm), each with its issue as it stood at the cut (searchAsOfIssueThen), read once
// for each distinct issue of those windows. columns are the candidates' columns read off a kept
// window (w); the issue's title, status and updated_at come from that read, and a window of no
// issue, or of an issue that read gives no row, takes its item's created_at (kept) as its
// updated_at. The issues are a MATERIALIZED member of the CTE's own WITH list, so no plan runs
// them again for each kept window, and their plan is under the arm's.
func searchAsOfKeptIssues(arm, cut, columns string) string {
	kept, issues := "meaning_"+arm+"_cut_candidates", "meaning_"+arm+"_issues"
	return `meaning_` + arm + `_candidates as (
  with ` + issues + ` as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from ` + kept + ` w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue` +
		searchAsOfIssueThen(cut, "key", "title", "status", "updated_at") + `
  )
  select ` + columns + `, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from ` + kept + ` w
    left join ` + issues + ` i on i.key = w.kept->>'issue_key'
)`
}

// searchAsOfIssueThen is the joins that give a meaning arm's read at the cut, a timestamptz
// literal, an issue under the alias i, after the read of the issue's present row under the alias
// present_issue. The first joins asof.IssueUnchangedAfter once for the present row, under the
// alias i_unchanged: no input the issues shadow reads changed after the cut. The second gives the
// issue's columns: the present row's where that holds, the issues shadow's at the cut (issues,
// which the store binds to its shadow) where it does not, and no row, which the cross join then
// drops, where the shadow holds none. Each arm of its union is gated by the first join's column
// alone, which PostgreSQL holds as a one-time filter of that arm, so the shadow is read for an
// issue that changed after the cut and for no other; OFFSET 0 keeps the first join a subquery of
// its own, so the test is not pulled up into both arms and made twice. The issue arm's test reads
// its issue so, and every other arm reads the issues of its kept windows so after its walk
// (searchAsOfKeptIssues). Every comparison the arm makes with the present row is made either way;
// only where the issue's columns come from moves.
//
// columns are the columns the arm reads of the issue. Where the test holds, each of them is the
// same in the present row as in the shadow:
//
//   - key, project_key and created_by: the row's own in the issues shadow, which no write changes
//     after the insert.
//   - title, status and updated_at: asof.IssueUnchangedAfter says why.
func searchAsOfIssueThen(cut string, columns ...string) string {
	now := make([]string, len(columns))
	then := make([]string, len(columns))
	for index, column := range columns {
		now[index] = "present_issue." + column
		then[index] = "x." + column
	}
	return `
                cross join lateral (select ` + asof.IssueUnchangedAfter("present_issue", cut) + ` as unchanged offset 0) i_unchanged
                cross join lateral (
                  select ` + strings.Join(now, ", ") + ` where i_unchanged.unchanged
                  union all
                  select ` + strings.Join(then, ", ") + ` from issues x where x.key = present_issue.key and not i_unchanged.unchanged
                ) i`
}

// searchAsOfVersionThen is the lateral select that gives a meaning arm's test at the cut, a
// timestamptz literal, the body of the version that the post aliased post of kind had at the cut
// in the keyword table, under the alias v, whether the post changed after the cut or not
// (searchAsOfVersionAt). The test compares that body with the present text, so a window whose
// post's text changed after the cut with no event, which the post's asof test, a read of its
// events, does not see, is not taken. Beside it is the version's project_key, the project its post
// belongs to (its issue's, else its document's, null for a post on a conversation's file), which
// the arm's access test reads in place of the post's issue (searchAsOfReadable): no write moves a
// post between projects, so it is the post's project now as at the cut.
func searchAsOfVersionThen(kind, post, cut string) string {
	return searchAsOfVersionAt(kind, post+".id::text", "n.body, n.project_key", cut)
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
//     (searchAsOfItemMap over asks, v.body = k.question || ' ' ||
//     ask_search_suffix(...)), so it skips an ask whose present wording is the one a restore gave
//     back. The snippet is left out whichever arm found the hit.
//
// A request at no cut leaves out nothing and sends no statement.
func (s *server) searchAsksAtTheCut(ctx context.Context, results []displaymodel.SearchResult, trees bool) error {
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
				leaveOut(ctx, place+"/snippet_tree_task_comments")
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
