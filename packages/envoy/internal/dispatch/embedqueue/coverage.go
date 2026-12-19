package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// coverageStatementRows bounds how many keys one coverage statement examines: each step of the
// pass reads its table one window of this many primary keys a statement (coverStep), and each
// statement is its own short transaction, so a pass over a large database never holds locks a
// live write would wait behind for longer than one small statement takes. No later window
// rescans the prefix examined by earlier windows.
const coverageStatementRows = 500

// identityRecheckInterval is how long, plus up to a tenth again, Run's coverage loop waits
// between runs of the identity steps and the record step (runCoverage, recheckCoverage), and
// after a failed run before it tries that run again. While a rolling deploy that changes the
// identity still has an old-configuration process embedding, that process commits vectors the
// new identity must drop; ten minutes was the whole pass's period before, and nothing faster is
// owed to a vector search already filters out by identity. The wait runs on the queue's clock
// (Deps.Clock), so a test that wants the recheck moves that clock there: this is the one interval
// the coverage loop runs under.
const identityRecheckInterval = 10 * time.Minute

// issueKind is the one kind of row meaning search ranks that no indexer owns, and so the one
// kind this pass builds: insertMissingIssues and repairStaleIssues, the two statements that
// build a kind, are the issue's alone and take it as $1::text. A window kind
// (windowCoverageKinds) has no statement of that sort at all.
const issueKind = "issue"

// issueText is an issue's text over issues i: the expression its write-time triggers enqueue,
// byte for byte (0073, 0140, 20261211140312), and the one the queue builds for an issue a new
// version of its spec owes its text (claimOwedStatement, migration 20261209213003).
const issueText = `issue_embedding_text(i.title, issue_embedding_spec(i.key))`

// contentHash renders embeddings_enqueue's own content_hash expression (0072, 0118) over the text
// expression expr, so a hash computed here equals the content_hash a trigger would store for that
// text.
func contentHash(expr string) string {
	return "encode(sha256(convert_to(" + expr + ", 'UTF8')), 'hex')"
}

// issueRows renders rows from an issue source named i, under condition of, as (id, text, hash,
// written_at). The repair's find reads the materialized window itself; changes read only the
// supplied issue keys. insertMissingIssues filters these rows through issueItems. The coverage
// counts read an issue's class from its state row (search_coverage_issues), which
// search_coverage_issue_refresh (migration 20261124011834_search_coverage_counts) computes as
// main's coverage statement did, building an issue's text only where the inputs it was built from
// have changed.
//
// id and text are the issue's write-time triggers' own expressions, byte for byte (issueText),
// so a row this pass writes is the row a trigger would have written, and a row a trigger wrote is
// never seen as stale. hash is embeddings_enqueue's own content_hash expression over that text
// (contentHash), so an item's hash equals the content_hash its trigger would store. What it
// selects from is the items search ranks (api/search.go's meaning candidate CTEs), which the
// trigger can exceed.
//
// Issues whose text has nothing to embed are kept in: repairStaleIssues needs them, so a row
// whose issue's text became empty with the trigger off takes that text and the queue settles it,
// dropping the vector of the text the item no longer holds.
func issueRows(from, of string) string {
	return `select s.id, s.text, ` + contentHash("s.text") + ` as hash, s.written_at
	from (select i.key as id, ` + issueText + ` as text, i.created_at as written_at from ` + from + ` where ` + of + `) s`
}

// issueItems is issueRows of the issues worth a vector: those whose text has something to embed
// (not nothingToEmbed, which is the empty string or white space alone). An item with nothing to
// embed is not covered, since it matches nothing by meaning, so insertMissingIssues gives it no
// row and the queue settles the row it already holds with no vector. The coverage counts apply the
// same test their own way (search_coverage_issue_refresh's has_text).
func issueItems(of string) string {
	return issueRows("issues i", of) + " where not " + nothingToEmbed("s.text")
}

// windowCoverageKinds is every kind whose rows the writers of windows own: one row per window
// of a document's, a comment's, a message's blocks or of an ask's parts (INFRA-370). Migration
// 20261102233626 and the three after it dropped the whole-text triggers these replace, so
// every such row is written by the block-index tick's window arm, which writes the windows of
// every comment, message, ask and document whose blocks a write recorded and whose windows it
// left to that tick (INFRA-988). No statement of this pass may invent one: the pass has no way
// to window an owner, and a row it inserted for a window that no longer exists would be
// embedded for ever at a text no reader can reach. So no statement here builds a window row
// (insertMissingIssues and repairStaleIssues are the issue's alone), a window kind takes the
// settling and the identity steps alone (coverPass), and it is counted in the report from its
// own rows (windowEmbedded, windowUnembedded).
var windowCoverageKinds = []string{"document_block", "comment_block", "message_block", "ask_part"}

// WindowCoverageKinds is the set of window kinds the coverage pass counts separately.
func WindowCoverageKinds() []string { return slices.Clone(windowCoverageKinds) }

// windowItems is the test a row of embeddings meets to be an item of a window kind the report
// counts: a row of a window kind (windowCoverageKinds), since a window exists only while the
// write that made it says so, whose text has something to embed (somethingToEmbed).
// windowEmbedded and windowUnembedded split those rows into current-text and other rows.
// Each half is word for word the predicate of the partial index the report probes (migrations
// 20261124011835 and 20261124011836). Keep the anchored kind regex: unlike a kind list it gives
// no other btree an access condition and proves no other partial index's predicate. The report
// reads the oldest lacking row from each half by its equality keys and pending_since order.
// The bounded recount instead reads primary-key ranges (windowPartStatement); it does not use
// these predicates to choose a full-table access path.
// A change to either predicate needs matching replacement indexes, or the report must scan and
// filter text instead of probing the first entry of each half.
var (
	windowItems      = "kind ~ '^(" + strings.Join(windowCoverageKinds, "|") + ")$' and " + somethingToEmbed("text_snapshot")
	windowEmbedded   = windowItems + " and embedding is not null and embedded_hash = content_hash"
	windowUnembedded = windowItems + " and (embedding is null or embedded_hash is distinct from content_hash)"
)

// issueSourceFrom is every issue (issues i) beside what its source (issueSource) is computed from
// and compared with, for the step that records sources (recordIssueSources) and, through the same
// joins over a window of issues (issueSourceJoins), for the recount's find of the issues whose
// state rows are stale (staleIssueKeys):
//
//   - spec: the id and the row version (xmin) of the latest version of the issue's primary
//     document, the version whose markdown issue_embedding_spec (0140) returns. That function
//     joins artifacts to artifact_versions; this reads the primary document's id first, so the
//     version is the first row of a backward scan of artifact_versions_artifact_id_number_key and
//     no other version of the document is read or sorted. Both name the same version:
//     artifacts_one_primary, unique on (issue_key) where is_primary, makes the subquery one id or
//     none (none gives no row, as the join gives none), and unique (artifact_id, number) makes the
//     highest number one version. It reads no markdown: reading every issue's spec on every call
//     is the cost the source exists to save.
//   - e: the issue's embeddings row, when it has one.
//   - r: the issue's recorded source (embedding_issue_sources), when it has one.
//
// Migration 20261124011834_search_coverage_counts's search_coverage_issue_refresh renders the two
// again, word for word, and TestTheRefreshAndTheRecountRenderAnIssuesInputsAlike holds the two
// renderings equal. Were they to differ no count would be wrong, but every refresh would build and
// hash its issue's text and every recount would find every issue stale.
const issueSourceFrom = `issues i` + issueSourceJoins

// issueSourceJoins supplies the same source inputs to an issues scan or a materialized issue
// window named i. Reading the window directly avoids another scan of the issues table.
const issueSourceJoins = `
	left join lateral (
		select v.id, v.xmin
		from artifact_versions v
		where v.artifact_id = (select a.id from artifacts a where a.issue_key = i.key and a.is_primary)
		order by v.number desc
		limit 1
	) spec on true
	left join embeddings e on e.kind = '` + issueKind + `' and e.id = i.key
	left join embedding_issue_sources r on r.key = i.key`

// issueSource is an issue's source over issueSourceFrom: the inputs its text is built from as
// they stand - the latest primary version's id and xmin ('-' for each when there is none), its
// row's content_hash ('-' with no row) and its title, never null - joined by ':'.
// recordIssueSources records it where the row's content_hash is the hash of the issue's current
// text. Where the recorded source still equals it, the title, the latest primary version (by id
// and row version) and content_hash are all the ones that step checked, so the issue's text is
// the one whose hash is content_hash, and search_coverage_issue_refresh reads the hash from there.
//
// Every change of an input changes it: a title edit, with or without the trigger; a new spec
// version; a version's markdown changed in place, with or without triggers, which gives the row a
// new xmin; and a trigger's write of a new text, which changes content_hash. A restore gives every
// row a new xmin, so every issue falls back to building and hashing its text until the next run
// of recordIssueSources. Its one false match is theoretical: a version changed in place whose new
// xmin repeats the recorded one after 2^32 transactions, with content_hash and title unchanged.
const issueSource = `coalesce(spec.id::text, '-') || ':' || coalesce(spec.xmin::text, '-') || ':' || coalesce(e.content_hash, '-') || ':' || i.title`

// issueTextHash is the hash of an issue's current text (issueText) over issues i, as its trigger
// would store it (contentHash): what the record step checks a row's content_hash against.
var issueTextHash = contentHash(issueText)

// coverStatement is one step of the coverage pass: what it changes among the rows of one table,
// read one window of at most coverageStatementRows primary keys a statement, in key order, from
// the first key to the last, the window after the last key the window before it examined. A
// window that held fewer keys than it could ends the walk. The walk examines every key of the
// table once a run, whatever the step changes or finds owed: a statement limited to the rows it
// changes would read again, in each statement, every key the statements before it had read and
// left as they stand, growing with the square of the rows the step leaves (coverStep).
//
// find reads one window. Its parameters are the first findArgs of the step's own (coverStep.args),
// then the window's size (coverStep.rows), its lower key and whether it is first.
// It answers one row (coverFind): the last key of the window, null for an empty one, how many keys
// it holds, and the keys of it the step owes a change, in key order, each with the content_hash
// it was found at (seen, null where change takes none) and a vector flag used to size changes.
//
// change tests again what made each key owed. Its parameters are all of the step's own, then the
// keys and, where seen, their original content_hash values. A change that keeps vectors weighs
// the rows before updating them (retainedVectorChange). It also takes statementBudget(kind) and
// hnswInserts(kind), and returns the number changed and the first key past that insert budget, so
// it rewrites one row holding a vector. The next change resumes at that key, using the same
// original hashes. This weighs each row's vector as the change reads it, and its update checks it
// again on the row's newest version, not the find's: a worker may commit a vector between find and
// change, or during the change. Such a change runs under the server's bound (runBounded). A change
// that clears vectors, or writes no embeddings, takes the window's keys in one statement.
type coverStatement struct {
	find     string
	findArgs int
	change   string
	seen     bool
	// keepsVectors is whether a row change writes still holds its vector.
	keepsVectors bool
	// refusals is whether the change answers its count and the ids it was refused the meaning
	// vector owner key of (vectorClear), rather than a command tag.
	refusals bool
}

// coverFind renders a coverStatement's find from its window, a select of the window's rows named
// key in key order, which the statement materializes as win, so it reads each key once and no more
// of them than the window holds, and owed, a select over win of the keys the step owes a change,
// as (key, seen, vector).
func coverFind(window, owed string) string {
	return `
	with win as materialized (` + window + `),
	owed as (` + owed + `)
	select (select w.key from win w order by w.key desc limit 1), (select count(*) from win),
	       array(select o.key from owed o order by o.key),
	       array(select o.seen from owed o order by o.key),
	       array(select o.vector from owed o order by o.key)`
}

// embeddingsWindow is a find over a kind's rows of embeddings ($1), in primary-key order, at most
// limit keys after after, or from after inclusively in the first window. The explicit lower bound
// remains an index condition in a generic plan; the residual excludes at most the cursor's row.
func embeddingsWindow(owes, limit, after, first string) string {
	return coverFind(`
		select id as key, `+owes+` as owes, embedding is not null as vector
		from embeddings
		where kind = $1 and id >= `+after+` and (id > `+after+` or `+first+`)
		order by id
		limit `+limit, `
		select key, null::text as seen, vector from win where owes`)
}

// issuesWindow reads issue keys and the inputs the repair and recorder need, with the same
// primary-key lower-bound rule as embeddingsWindow.
func issuesWindow(limit, after, first string) string {
	return `select i.key, i.title, i.created_at from issues i
		where i.key >= ` + after + ` and (i.key > ` + after + ` or ` + first + `)
		order by i.key limit ` + limit
}

// retainedVectorChange renders a change that keeps vectors. candidates selects the rows to change,
// as (kind, id, vector, ...) in id order; budget and weight are the parameters for
// statementBudget(kind) and hnswInserts(kind), so the budget always admits the first row holding a
// vector. The update's SET and any additional predicate use the weighed row w. A row beyond the
// budget is not changed; the result returns its first key so the next statement resumes there. The
// update changes a row only where its newest version holds a vector only if the weighed one did
// (w.vector or e.embedding is null): under READ COMMITTED an update that meets a row committed
// after the statement's snapshot checks its WHERE again against that newest version, so a row a
// worker gave a vector after the snapshot, which the budget did not weigh, is left for the next
// pass. A candidates select that locks its rows (for update skip locked) reads their newest
// versions already; rows it skips are left for the next pass. Never replaces a repair's original
// seen hash.
func retainedVectorChange(candidates, set, guard, budget, weight string) string {
	return `
	with candidates as materialized (` + candidates + `),
	weighed as materialized (
		select candidates.*, sum(case when vector then ` + weight + ` else 0 end) over (order by id) as inserts
		from candidates
	),
	changed as (
		update embeddings e set ` + set + `
		from weighed w
		where e.kind = w.kind and e.id = w.id and w.inserts <= ` + budget + ` and (w.vector or e.embedding is null)` + guard + `
		returning 1
	)
	select (select count(*) from changed),
	       (select id from weighed where inserts > ` + budget + ` order by id limit 1)`
}

// insertMissingIssues adds a pending row for each issue ($1::text is issueKind) of the window that
// has none, exactly as the trigger's embeddings_enqueue would insert it. The find reads which of
// the window's issues have no row; the insert builds the text of those alone, and gives a row to
// each whose text has something to embed (issueItems). ON CONFLICT DO NOTHING, never DO UPDATE: a
// row a trigger inserts between the find and the insert holds text at least as fresh as what the
// insert read, and DO UPDATE would revert it to the older text.
//
// project_key is the issue's own, read through embeddings_owner_project_key (migration
// 20261109120000) - the expression embeddings_enqueue itself writes, so this insert is still
// byte for byte the row the trigger would have made. It is the one insert into embeddings that
// does not go through one of the two enqueue functions, and a row it left unlabelled would be
// returned by no project-scoped meaning search (api/search.go).
var insertMissingIssues = coverStatement{
	find: coverFind(issuesWindow("$2", "$3", "$4"), `
		select w.key, null::text as seen, false as vector from win w
		where not exists (select 1 from embeddings e where e.kind = $1::text and e.id = w.key)`),
	findArgs: 1,
	change: `
	insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
	select $1::text, item.id, item.text, item.hash, embeddings_owner_project_key($1::text, item.id)
	from (` + issueItems(`i.key = any($2::text[])`) + `) item
	where not exists (select 1 from embeddings e where e.kind = $1::text and e.id = item.id)
	on conflict (kind, id) do nothing`,
}

// repairStaleIssues points each issue row of the window whose content_hash is not the hash of the
// issue's current text (text changed with the trigger off, as a restore or replication does) at
// that text, starting the row's wait and attempts again as embeddings_enqueue does on a text
// change; a text with nothing to embed is repaired too, and scanPending then settles the row.
// It is a compare-and-swap: the find captures each stale row's content_hash as seen, and the
// update writes only where the row still holds seen and is still stale. Under READ COMMITTED an
// update that finds its row changed since the statement's snapshot re-checks its WHERE against the
// newest version, so a trigger write committing after the find or the update's read makes the
// update skip that row, keeping the trigger's text, hash, claim and counters. It never replaces
// seen with the newest row's hash. A repaired row keeps its vector, weighed within the statement's
// HNSW insert budget (retainedVectorChange).
//
// The change takes no row lock but its update's own, FOR NO KEY UPDATE, since it changes no key
// column of embeddings, and it locks no issue: its select reads the issues' titles, and a
// statement that reads issues, artifacts or projects takes no row lock at all outside the owner
// lock's own code (api's TestNoForUpdateOnOwnerTables). The rows it must keep stable are the
// embeddings rows it writes, from its weighing to its write: their content_hash, the swap's
// guard, and whether they hold a vector, the budget's weight. Its update reads both again on the
// newest version of each row (the guard and retainedVectorChange's vector test), so a row a
// commit changed since the snapshot is skipped rather than written past either, and the issue
// rows it reads need no lock, since a write of an issue's text with its trigger on rewrites the
// row's content_hash, and one with its trigger off is the next pass's to repair. Its update takes
// its rows without SKIP LOCKED, so it would wait for a row another transaction holds, a worker's
// commit or a trigger write; the statement's 1 ms lock try (transactionWriteBound,
// transactionBoundSetting), which ends every heavyweight lock wait, pgvector's HNSW update page
// lock included, refuses it instead, and the pass leaves its keys to the next pass (apply).
var repairStaleIssues = coverStatement{
	find: coverFind(issuesWindow("$2", "$3", "$4"), `
		select e.id as key, e.content_hash as seen, e.embedding is not null as vector
		from (`+issueRows("win i", "true")+`) item
		join embeddings e on e.kind = $1::text and e.id = item.id
		where e.content_hash <> item.hash`),
	findArgs: 1,
	change: retainedVectorChange(`
		select e.kind, e.id, found.seen, item.text, item.hash, e.embedding is not null as vector
		from unnest($2::text[], $3::text[]) as found (id, seen)
		join (`+issueRows("issues i", `i.key = any($2::text[])`)+`) item on item.id = found.id
		join embeddings e on e.kind = $1::text and e.id = found.id
		where e.content_hash = found.seen and e.content_hash <> item.hash
		order by e.id`, `
		text_snapshot = w.text, content_hash = w.hash, attempt_count = 0,
		confirmed_failures = 0, dead = false, dead_model = null, next_attempt_at = now(),
		pending_since = now()`, ` and e.content_hash = w.seen`, "$4", "$5"),
	seen:         true,
	keepsVectors: true,
}

// recordIssueSources records the source (issueSource) of each issue of the window whose current
// source is not the one recorded, or that has none recorded, and whose embeddings row holds the
// issue's current text (its content_hash is issueTextHash), into embedding_issue_sources, so the
// refresh of an issue's state row (search_coverage_issue_refresh) reads those issues' hashes from
// their rows. An issue with no row, or whose row's text is stale, is not recorded, and the refresh
// builds and hashes its text: repairStaleIssues points a stale row at the current text, and the
// next run records it. The source and the hash are the very strings the refresh uses, so what this
// records is what the refresh compares. The find reads which of the window's issues hold a row
// and a source not recorded, from their inputs alone; the insert builds and hashes the text of
// those alone.
//
// The hash is compared inside a CASE that asks first whether the recorded source differs, so the
// text of an issue whose source is already recorded is neither built nor hashed. Written as a
// plain conjunct, the comparison of content_hash with the hash names i and e alone, and Postgres
// evaluates it where it joins issues to embeddings (as that join's Hash Cond or Join Filter),
// below the join with r the source test needs: a run that recorded nothing still built and hashed
// every issue's text, and each statement of the boot run hashed again every issue the statements
// before it had recorded, so the boot run grew with the square of the issues (19.0 s to record
// 11,151 issues, 59.3 s for 22,302). The CASE names r, so it is evaluated above that join, and
// Postgres runs a CASE's branch only where it is chosen. content_hash IS NOT NULL stands beside
// it because a CASE is not strict: that term is what still lets Postgres join embeddings as an
// inner join, as the strict comparison let it before.
//
// It is idempotent and safe beside a live write and beside another process's run. It writes
// embedding_issue_sources alone, never embeddings, so it changes nothing the triggers wrote. A
// source names every input of the text it was checked against, so a write that commits after
// this statement's snapshot leaves a source that no longer matches the inputs the refresh reads,
// and the refresh falls back to the hash: a recorded source is never trusted beyond the inputs it
// names. Two runs recording one issue at once write the same source, and the DO UPDATE's WHERE
// makes the second write nothing.
var recordIssueSources = coverStatement{
	find: coverFind(issuesWindow("$1", "$2", "$3"), `
		select i.key, null::text as seen, false as vector
		from win i `+issueSourceJoins+`
		where e.content_hash is not null and r.source is distinct from (`+issueSource+`)`),
	change: `
	insert into embedding_issue_sources (key, source)
	select i.key, ` + issueSource + `
	from ` + issueSourceFrom + `
	where i.key = any($1::text[])
	  and e.content_hash is not null
	  and case when r.source is distinct from (` + issueSource + `) then e.content_hash = ` + issueTextHash + ` else false end
	on conflict (key) do update set source = excluded.source
	where embedding_issue_sources.source is distinct from excluded.source`,
}

// dropForeignVectors takes each of the window's rows of the kind holding a vector another identity
// made ($2 is the configured one) out of the HNSW index's rows: search compares a stored vector
// only with a query vector of its own identity, and leaving foreign vectors in the index would cost
// filtered search recall. Every row of the kind, not only the ones this pass builds, so no foreign
// vector survives anywhere. A row embedded at its current text (embedded_hash = content_hash) has
// no claim on it, so it becomes pending now with fresh attempts; a row already pending keeps its
// claim, backoff and pending_since. SKIP LOCKED leaves a row a worker is committing to the next
// pass. Once done the row matches no longer, so a second pass changes nothing. Cover runs it only
// while the configured identity is the active one (embedderActive), so two processes configured
// differently never drop each other's vectors in turn, and only once the configured embedder has
// answered (decideIdentitySteps): a vector dropped for an embedder that cannot embed leaves its
// item with no vector at all. The row it writes holds no vector, so no HNSW index takes it again.
// It clears a vector, so it changes only the rows whose meaning vector owner key it holds too
// (vectorClear).
var dropForeignVectors = coverStatement{
	find:     embeddingsWindow("embedding is not null and model is distinct from $2", "$3", "$4", "$5"),
	findArgs: 2,
	change: vectorClear(`
		select kind, id, true as vector from embeddings
		where kind = $1 and id = any($3::text[]) and embedding is not null and model is distinct from $2
		for update skip locked`, `
		embedding = null, model = null, embedded_hash = null, embedded_at = null,
		attempt_count = case when e.embedded_hash = e.content_hash then 0 else e.attempt_count end,
		confirmed_failures = case when e.embedded_hash = e.content_hash then 0 else e.confirmed_failures end,
		next_attempt_at = case when e.embedded_hash = e.content_hash then now() else e.next_attempt_at end,
		pending_since = case when e.embedded_hash = e.content_hash then now() else e.pending_since end`),
	refusals: true,
}

// vectorClear renders a change that can clear vectors, over picked, which selects the rows to
// change as (kind, id, vector) and locks them FOR UPDATE SKIP LOCKED, and set, the update's SET
// over e. A cleared vector runs the clear trigger, which takes the row's meaning vector owner key,
// and the meaning vector fill or an owner repair may hold it, so owned keeps a row that holds a
// vector only where the statement holds that key too, tried without waiting
// (store.MeaningVectorOwnerTry), and the update changes only owned's rows. It answers how many
// rows it changed and the ids of the rows it was refused the key of, which the pass changes again.
func vectorClear(picked, set string) string {
	return `
	with picked as materialized (` + picked + `),
	owned as materialized (
		select kind, id from picked
		where not vector or kind not in ` + store.MeaningVectorKindList + ` or ` + store.MeaningVectorOwnerTry("kind", "id") + `
	),
	changed as (
		update embeddings e set ` + set + `
		from owned where e.kind = owned.kind and e.id = owned.id
		returning 1
	)
	select (select count(*) from changed),
	       array(select id from picked where (kind, id) not in (select kind, id from owned))`
}

// readmitForeignDead gives each of the window's rows of the kind confirmed dead under another
// identity ($2 is the configured one; 0118 recorded embed.BedrockModel for every row dead before
// it, and only a row the release before 0118 confirmed dead during the roll records none) this
// identity's attempts, once: the content failed against another model or place, which says nothing
// about this one. A row that dies again records the configured identity (retryRows) and is not
// re-admitted again. Like dropForeignVectors, Cover runs it only while the configured identity is
// active and once the configured embedder has answered: attempts against an embedder that cannot
// embed would only fail. SKIP LOCKED leaves a row a write is changing to the next pass. A dead row
// can still hold the vector of an earlier text, which the re-admission keeps (keepsVectors).
var readmitForeignDead = coverStatement{
	find:     embeddingsWindow("dead and dead_model is distinct from $2", "$3", "$4", "$5"),
	findArgs: 2,
	change: retainedVectorChange(`
		select kind, id, embedding is not null as vector from embeddings
		where kind = $1 and id = any($3::text[]) and dead and dead_model is distinct from $2
		order by id
		for update skip locked`, `
		dead = false, confirmed_failures = 0, attempt_count = 0, next_attempt_at = now(),
		pending_since = now(), dead_model = null`, "", "$4", "$5"),
	keepsVectors: true,
}

// settleDeadNothingToEmbed settles each of the window's dead rows of the kind whose text has
// nothing to embed ($2 is the configured identity) as scanPending settles a pending one, which a
// dead row never reaches: such a row died from a model service refusing its text (Azure AI Foundry
// answers HTTP 500 to an empty input) before the queue settled these, and it needs no vector. SKIP
// LOCKED leaves a row a write is changing to the next pass; a row the write gives text to embed
// matches no longer, its trigger having made it alive and pending. Settling clears the vector, so
// no HNSW index takes the row again.
var settleDeadNothingToEmbed = coverStatement{
	find:     embeddingsWindow("dead and "+nothingToEmbed("text_snapshot"), "$2", "$3", "$4"),
	findArgs: 1,
	change: vectorClear(`
		select kind, id, embedding is not null as vector from embeddings
		where kind = $1 and id = any($3::text[]) and dead and `+nothingToEmbed("text_snapshot")+`
		for update skip locked`, settledNothingToEmbed("$2")),
	refusals: true,
}

// foreignRows tells whether any row of the covered kinds (coverageKinds) holds what
// dropForeignVectors or readmitForeignDead would change for the configured identity ($1): a vector
// another identity made (`embedding is not null and model is distinct from $1`), or a row dead
// under another identity (`dead and dead_model is distinct from $1`). It reads a few blocks of two
// indexes to answer it, however many rows the covered kinds hold.
//
// No index reads `is distinct from`, so a statement that tests it reads every row of the covered
// kinds when no row of another identity exists, which is what the pass finds on every run but those
// after an embedder change. The identity is never null, being a Go string, and for text under a
// deterministic collation, as the database's default is, a <> b holds exactly where a < b or a >
// b does. So a column is distinct from the identity exactly where it sorts below it, sorts above
// it or is null, and each arm asks those three: the first entry below the identity, the first
// above it and the first null, of migration 20261204071104_embeddings_vector_model's index (model,
// over the covered kinds' rows with a vector) for the vector arm and of
// 20261204071105_embeddings_dead_model's (dead_model, over their dead rows) for the dead arm.
// coalesce answers its first argument that is not null and evaluates none after it, so the
// statement stops at the first probe that finds a row.
//
// Each probe orders by its index's key and stops at its first row, and is a scalar subquery.
// Postgres prices an exists, and an unordered limit 1, for the first row it expects to meet, and
// under the generic plan it takes `model < $1` to keep a third of the rows, so a sequential scan
// looks as cheap as the index: written as the three tests in exists arms, the statement still read
// embeddings by a Seq Scan there (66,630 blocks). A sequential scan must read and sort every
// matching row to answer an ordered probe, so the ordered read of the index is the plan whatever
// the statistics say, and each probe reads one descent of its index (12 blocks for all six,
// measured locally under both plans). An exists would not keep the order: simplify_EXISTS_query
// strips the order by and the limit inside one.
//
// The kinds are literals (coverageKindsIn), not a parameter: the planner reads a partial index only
// where it proves the index's predicate from the statement's conditions, and under the generic plan
// `kind = any($1)` has no value to prove one from. The list is the two indexes' kind test word for
// word, so a change to coverageKinds is a change to both indexes too, and owes a migration that
// builds them again with it; without one the answer stays right and each probe reads embeddings
// by a scan again. TestForeignRowsAnswersWhatMainsStatementAnswers holds its answers, and
// TestForeignRowsReadsEmbeddingsThroughTheModelIndexes holds its plans.
var foreignRows = func() string {
	probe := func(rows, test, order string) string {
		return `(select true from embeddings where ` + coverageKindsIn + ` and ` + rows + ` and ` + test + ` order by ` + order + ` limit 1)`
	}
	return `
	select coalesce(
	       ` + probe("embedding is not null", "model < $1", "model") + `,
	       ` + probe("embedding is not null", "model > $1", "model desc") + `,
	       ` + probe("embedding is not null", "model is null", "model") + `,
	       ` + probe("dead", "dead_model < $1", "dead_model") + `,
	       ` + probe("dead", "dead_model > $1", "dead_model desc") + `,
	       ` + probe("dead", "dead_model is null", "dead_model") + `,
	       false)`
}()

// foreignRowsLeft counts the rows foreignRows looks for, the vectors and the dead rows apart, for
// the warning Cover logs when it leaves them in place.
const foreignRowsLeft = `
	select count(*) filter (where embedding is not null and model is distinct from $2),
	       count(*) filter (where dead and dead_model is distinct from $2)
	from embeddings where kind = any($1)`

// coverageKinds is every kind meaning search covers, the one this pass builds (issueKind)
// and the window kinds the indexers own (windowCoverageKinds), and the argument foreignRowsLeft
// takes. foreignRows names them as literals instead (coverageKindsIn).
var coverageKinds = append([]string{issueKind}, windowCoverageKinds...)

// coverageKindsIn is the test a row of embeddings meets to be of a covered kind (coverageKinds),
// each kind a literal, as foreignRows' probes name it: `kind in ('issue', 'document_block', …)`, in
// coverageKinds' order. It is, word for word, the kind test of the predicates of the two indexes
// those probes read (migrations 20261204071104_embeddings_vector_model and
// 20261204071105_embeddings_dead_model), so the planner proves each index's predicate from it
// under any plan; foreignRows says why the kinds are no parameter there.
var coverageKindsIn = "kind in ('" + strings.Join(coverageKinds, "', '") + "')"

// coverStep is one step of the coverage pass over one kind: its statement, its own arguments, the
// window's size (coverageStatementRows), and the counter what it changes adds to.
type coverStep struct {
	changed   *int64
	statement coverStatement
	args      []any
	rows      int
}

// querier is what the pass's statements run on: the store's pool, or a transaction or connection a
// test holds open around a step or writes its seed rows through.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	batcher
}

// run walks step over every key of its table on the store's pool (walk), waking Run's scan loop
// after each statement that changed rows (Deps.signalEnqueued): the pass writes embeddings
// directly, so no notification announces what it made pending.
func (step coverStep) run(ctx context.Context, deps Deps, kind string) error {
	return step.walk(ctx, deps.Store.Pool, deps.signalEnqueued, kind)
}

// walk reads step's table through q one window a statement, from its first key to its last
// (coverStatement), and changes what each window owes, in key order, adding what each change
// statement changed to step's counter and calling changed after each statement that changed rows.
// The next window starts after the last key the window before it examined, whatever that window
// owed or changed, and a window that held fewer keys than its size ends the walk, so each key is
// read once a walk. A row a change skips (SKIP LOCKED), finds no longer owed, or was refused the
// lock of (apply), is left to the next pass. A window's read and a change that writes no row
// holding a vector each run within statementBound, the queue's work bound for one statement of its
// own, and a change that keeps vectors runs under the server's bound (apply).
func (step coverStep) walk(ctx context.Context, q querier, changed func(), kind string) error {
	own, limit := step.args, step.rows
	var after *string
	for {
		window, err := step.statement.read(ctx, q, own, limit, after)
		if err != nil {
			return fmt.Errorf("coverage pass: %s: %w", kind, err)
		}
		for start := 0; start < len(window.keys); {
			end := len(window.keys)
			if step.statement.keepsVectors {
				end = window.changeEnd(start)
			}
			n, cut, err := step.statement.apply(ctx, q, own, kind, window, start, end)
			if err != nil {
				return fmt.Errorf("coverage pass: %s: %w", kind, err)
			}
			if n > 0 {
				*step.changed += n
				changed()
			}
			if cut == nil {
				start = end
				continue
			}
			next := slices.Index(window.keys, *cut)
			if next <= start || next >= end {
				return fmt.Errorf("coverage pass: %s: change made no progress from %q (cut %q)", kind, window.keys[start], *cut)
			}
			start = next
		}
		if window.reached == nil || window.examined < int64(limit) {
			return nil
		}
		after = window.reached
	}
}

// coverWindow is what one read of a step's window answered (coverStatement's find): the last key
// it examined, nil for an empty window, how many keys it examined, and the keys of it the step
// owes a change in key order, each with the content_hash it was found at (nil where the change
// takes none) and a vector flag used only to size the keys sent to a change.
type coverWindow struct {
	reached  *string
	examined int64
	keys     []string
	seen     []*string
	vectors  []bool
}

// read reads at most limit keys following after, or from the beginning when after is nil.
// An explicit first-window flag includes even an empty primary key once, without weakening the
// index's lower bound on subsequent windows.
func (s coverStatement) read(ctx context.Context, q querier, own []any, limit int, after *string) (coverWindow, error) {
	ctx, cancel := context.WithTimeout(ctx, statementBound)
	defer cancel()
	lower := ""
	if after != nil {
		lower = *after
	}
	args := make([]any, s.findArgs, s.findArgs+3)
	copy(args, own[:s.findArgs])
	args = append(args, limit, lower, after == nil)
	var window coverWindow
	if err := q.QueryRow(ctx, s.find, args...).Scan(&window.reached, &window.examined, &window.keys, &window.seen, &window.vectors); err != nil {
		return coverWindow{}, fmt.Errorf("read the window after %q: %w", lower, err)
	}
	if len(window.seen) != len(window.keys) || len(window.vectors) != len(window.keys) {
		return coverWindow{}, fmt.Errorf("read the window after %q: %d keys, %d hashes and %d vector flags", lower, len(window.keys), len(window.seen), len(window.vectors))
	}
	return window, nil
}

// changeEnd sizes a change using the find's vector flags: a row holding a vector is a change of its
// own, and the rows holding none between such rows go in changes of at most coverChangeKeys keys.
// A change that carries a row's HNSW inserts then builds that row's text alone, so the inserts,
// which no timer ends, have all of the change's transaction bound (transactionWriteBound), and a
// change of rows holding none, which makes no insert, spends its bound on their texts. These flags
// are hints: retainedVectorChange checks the budget again on the rows it reads, in case a worker
// has committed a vector since the find.
func (window coverWindow) changeEnd(start int) int {
	if window.vectors[start] {
		return start + 1
	}
	for i := start + 1; i < len(window.keys); i++ {
		if i-start == coverChangeKeys || window.vectors[i] {
			return i
		}
	}
	return len(window.keys)
}

// coverChangeKeys is the most keys one change of rows holding no vector carries, so the texts it
// builds, whose pages follow its keys, stay well within its transaction's bound on a cold cache. On
// the recipe's fixture with the shared buffers emptied, at 0.687 ms a page read, repairStaleIssues
// built the texts of 500 issues in 4,642 page reads (3.3 to 5.5 s) and of 50 in 638 (0.73 s). One
// issue row's HNSW inserts read 2,170 to 2,920 pages (1.5 to 2.0 s, the most on a connection's
// first statement, which also reads the catalogs), and no timer ends them, so a row holding a vector
// goes alone, and its change's time is its own inserts and its one text.
const coverChangeKeys = 32

// apply changes the owed keys of window in [start, end). A change that keeps vectors runs under the
// server's whole-transaction bound on a write (transactionWriteBound), as a claim statement does,
// and returns its changed count and the first key past its HNSW insert budget, if any
// (retainedVectorChange); one PostgreSQL ended at the bound warns of each key it carried
// (warnRolledBack). A change that answers refusals runs under runBounded's bound. Either bounded
// change that PostgreSQL refused a lock at its 1 ms try (errLockRefused), such as a row a worker's
// commit holds, changed nothing: it logs each key it carried (store.MeaningVectorOwnerBusy) and
// leaves them to the next pass, as a row SKIP LOCKED skips. Any other change runs within
// statementBound and consumes all the given keys.
func (s coverStatement) apply(ctx context.Context, q querier, own []any, kind string, window coverWindow, start, end int) (int64, *string, error) {
	// The largest change has four additional arguments: keys, hashes, budget and weight.
	args := make([]any, len(own), len(own)+4)
	copy(args, own)
	args = append(args, window.keys[start:end])
	if s.seen {
		args = append(args, window.seen[start:end])
	}
	var n int64
	var cut *string
	var err error
	if s.keepsVectors {
		args = append(args, statementBudget(kind), hnswInserts(kind))
		err = runWithin(ctx, q, transactionWriteBound, func(results pgx.BatchResults) error {
			return results.QueryRow().Scan(&n, &cut)
		}, s.change, args...)
		if errors.Is(err, errPassedBound) {
			for _, key := range window.keys[start:end] {
				warnRolledBack(err, "coverage", kind, key)
			}
		}
	} else if s.refusals {
		var refused []string
		err = runBounded(ctx, q, func(results pgx.BatchResults) error {
			return results.QueryRow().Scan(&n, &refused)
		}, s.change, args...)
		for _, id := range refused {
			slog.Info(store.MeaningVectorOwnerBusy, "site", "coverage", "owner", meaningOwner(kind, id))
		}
	} else {
		bounded, cancel := context.WithTimeout(ctx, statementBound)
		var tag pgconn.CommandTag
		tag, err = q.Exec(bounded, s.change, args...)
		cancel()
		n = tag.RowsAffected()
	}
	if errors.Is(err, errLockRefused) && ctx.Err() == nil {
		for _, key := range window.keys[start:end] {
			slog.Info(store.MeaningVectorOwnerBusy, "site", "coverage", "owner", meaningOwner(kind, key), "error", err)
		}
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, fmt.Errorf("change %d keys from %q: %w", end-start, window.keys[start], err)
	}
	return n, cut, nil
}

// recordSources runs recordIssueSources over database as a coverStep, over every issue, adding
// what each statement recorded to recorded, but with no wake of Run's scan loop: it runs on Deps
// holding the store alone, whose nil enqueued signals nothing (Deps.signalEnqueued). The step
// writes no row of embeddings, so it leaves nothing pending, and a wake would only make the scan
// loop scan again for nothing - a statement an idle Run is held to never making
// (TestRunMakesNoStatementOnceItsBootDrainAndPassAreDone).
func recordSources(ctx context.Context, database *store.Store, recorded *int64) error {
	return coverStep{recorded, recordIssueSources, nil, coverageStatementRows}.run(ctx, Deps{Store: database}, issueKind)
}

// foreignRowsExist reports whether any row of the covered kinds (coverageKinds) carries an
// identity other than identity: a vector another model or place made, or a row dead under one.
func foreignRowsExist(ctx context.Context, deps Deps, identity string) (bool, error) {
	var foreign bool
	if err := deps.Store.Pool.QueryRow(ctx, foreignRows, identity).Scan(&foreign); err != nil {
		return false, fmt.Errorf("coverage pass: find other identities' rows: %w", err)
	}
	return foreign, nil
}

// decideIdentitySteps decides whether this pass runs its identity steps (dropForeignVectors,
// readmitForeignDead): only once the configured embedder has answered, since a misconfigured one
// (a misnamed Azure deployment answers 404 DeploymentNotFound) would otherwise drop, at its first
// pass, every vector the identity before it made, with nothing able to embed those items again.
// With no row those steps would change (foreignRows) it runs neither and calls the embedder zero
// times; skipped is false, as there is nothing to skip. With such rows it runs them, with no call,
// when an Embed this process's queue made has already succeeded (Deps.proven), and otherwise
// embeds embedCanary (proveEmbedder): a success is proof; a failure, a throttle included, skips
// them until a later run (runCoverage), logged once at WARN with the identity, the canary's
// error, and how many vectors and dead rows stay in place.
func decideIdentitySteps(ctx context.Context, deps Deps, identity string) (run, skipped bool, err error) {
	foreign, err := foreignRowsExist(ctx, deps, identity)
	if err != nil {
		return false, false, err
	}
	if !foreign {
		return false, false, nil
	}
	if deps.embedderProven() {
		return true, false, nil
	}
	canaryErr := proveEmbedder(ctx, deps)
	if canaryErr == nil {
		return true, false, nil
	}
	if ctx.Err() != nil {
		return false, true, fmt.Errorf("coverage pass: %w", ctx.Err())
	}
	var vectors, dead int64
	if err := deps.Store.Pool.QueryRow(ctx, foreignRowsLeft, coverageKinds, identity).Scan(&vectors, &dead); err != nil {
		return false, true, fmt.Errorf("coverage pass: count other identities' rows: %w", err)
	}
	slog.Warn("dispatch embedqueue: coverage pass left other identities' vectors and dead rows in place: the configured embedder has not embedded anything yet and a canary failed; they are handled once it answers",
		"identity", identity, "canaryError", canaryErr, "foreignVectorsLeft", vectors, "foreignDeadLeft", dead)
	return false, true, nil
}

// identityRun is what one run of the identity steps (runIdentitySteps) found and did.
type identityRun struct {
	// skipped is whether the run left rows of another identity in place: because this process's
	// embedder does not hold the active identity, or because that embedder has not answered yet.
	skipped bool
	// active is the embedder identity every process's queue works for (activeIdentity), and mine
	// whether it is this process's own.
	active              string
	mine                bool
	dropped, readmitted int64
}

// runIdentitySteps decides whether to run the identity steps and runs them over every covered
// kind when it does - the same kinds decideIdentitySteps looked for rows of another identity in
// (coverageKinds), the windows the indexers own among them, since an old-configuration process
// commits those vectors too. Only the process whose embedder holds the active identity
// (embedderActive) drops or re-admits anything, over any kind, and only once that embedder has
// answered (decideIdentitySteps). A process whose identity is not active sends no canary and
// changes nothing, but still reads whether rows of another identity exist, so its pass says
// whether it left any in place and its loop keeps looking (runCoverage): the identity it is
// configured with becomes the active one once no live process carries the one before it, and
// from then on its runs do the dropping.
func runIdentitySteps(ctx context.Context, deps Deps, identity string) (identityRun, error) {
	mine, active, err := deps.embedderActive(ctx)
	if err != nil {
		return identityRun{}, fmt.Errorf("coverage pass: %w", err)
	}
	result := identityRun{active: active, mine: mine}
	if !mine {
		foreign, err := foreignRowsExist(ctx, deps, identity)
		if err != nil {
			return identityRun{}, err
		}
		result.skipped = foreign
		return result, nil
	}
	run, skipped, err := decideIdentitySteps(ctx, deps, identity)
	if err != nil {
		return identityRun{}, err
	}
	result.skipped = skipped
	if !run {
		return result, nil
	}
	for _, kind := range coverageKinds {
		for _, step := range []coverStep{
			{&result.dropped, dropForeignVectors, []any{kind, identity}, coverageStatementRows},
			{&result.readmitted, readmitForeignDead, []any{kind, identity}, coverageStatementRows},
		} {
			if err := step.run(ctx, deps, kind); err != nil {
				return identityRun{}, err
			}
		}
	}
	return result, nil
}

// Cover is the coverage pass: for every covered kind (coverageKinds) it settles each dead row
// whose text has nothing to embed and, for the kind it builds (issueKind), adds a row for
// each item that has none, repairs each row whose text is stale and records, for each issue whose
// row holds its current text, the inputs that text was built from (recordIssueSources), so the
// refresh of the issue's state row (search_coverage_issue_refresh) need not build that text again;
// then, when the configured embedder's identity is the active one (embedderActive) and that
// embedder has answered (decideIdentitySteps), it drops each vector another identity made and
// re-admits each other row dead under another identity; and it logs one line with what it
// changed, whether it skipped those two steps, which identity is active, and the coverage that
// leaves (Coverage). A report that fails while ctx is live is logged with what the pass changed,
// at INFO when the counts are not filled yet (ErrCoverageNotFilled) and otherwise at WARN, and
// fails nothing: the steps before it are done, and a pass that failed on its report alone would
// be run again whole every identityRecheckInterval for as long as the report failed
// (runCoverage).
// Every step reads its table one window of coverageStatementRows keys a statement and changes what
// each window owes in short statements of its own (coverStep), and each is idempotent and safe
// beside a live write and beside another process's pass, so it takes no lease: every
// envoy-dispatch process runs it, as both do at boot during a rolling deploy, and a lease would
// let an old-configuration process's pass stand in for the new one's. Two processes configured
// with different embedders, as during a release that changes the embedder, do not drop each other's
// vectors in turn: only the process
// whose identity is active runs the two identity steps, over any kind, and the other sends no
// canary and drops nothing (activeIdentity says which identity is active, and when that changes).
//
// A kind the indexers own (windowCoverageKinds) takes the settling and the identity steps
// alone. The pass has no way to window an owner, so a row it added would name a window nothing
// wrote, and every whole-text row the block-index tick retires would come back at the next
// boot, be embedded again, and be retired again, for ever.
func Cover(ctx context.Context, deps Deps) error {
	_, err := coverPass(ctx, deps)
	return err
}

// coverPass is Cover, returning what its identity steps found for runCoverage.
func coverPass(ctx context.Context, deps Deps) (identityRun, error) {
	identity := deps.Embedder.Identity()
	var added, repaired, recorded, settled int64
	// Every covered kind settles its dead rows with nothing to embed; only the kind this pass
	// builds (issueKind) takes the other three steps, since no statement here may invent a
	// window.
	for _, kind := range coverageKinds {
		step := coverStep{&settled, settleDeadNothingToEmbed, []any{kind, identity}, coverageStatementRows}
		if err := step.run(ctx, deps, kind); err != nil {
			return identityRun{}, err
		}
	}
	for _, step := range []coverStep{
		{&added, insertMissingIssues, []any{issueKind}, coverageStatementRows},
		{&repaired, repairStaleIssues, []any{issueKind}, coverageStatementRows},
	} {
		if err := step.run(ctx, deps, issueKind); err != nil {
			return identityRun{}, err
		}
	}
	// After the repair, so a row it pointed at its issue's current text is recorded now.
	if err := recordSources(ctx, deps.Store, &recorded); err != nil {
		return identityRun{}, err
	}
	// Settling runs first, so a dead row with nothing to embed is never what makes the pass
	// send a canary.
	steps, err := runIdentitySteps(ctx, deps, identity)
	if err != nil {
		return identityRun{}, err
	}
	changed := []any{
		"identity", identity, "activeIdentity", steps.active, "added", added, "repaired", repaired,
		"issueSourcesRecorded", recorded, "foreignVectorsDropped", steps.dropped, "deadNothingToEmbedSettled", settled,
		"foreignDeadReadmitted", steps.readmitted, "identityStepsSkipped", steps.skipped,
	}
	report, err := Coverage(ctx, deps.Store, identity)
	if err != nil {
		if ctx.Err() != nil {
			return identityRun{}, fmt.Errorf("coverage pass: %w", err)
		}
		// The counts loop fills the counts only once the server listens, after this pass has
		// started, so the first start after the migration that made them finds them not filled.
		if errors.Is(err, ErrCoverageNotFilled) {
			slog.Info("dispatch embedqueue: coverage pass; the search coverage counts are not filled yet, so it reports no coverage", changed...)
			return steps, nil
		}
		slog.Warn("dispatch embedqueue: coverage pass report failed", append([]any{"error", err}, changed...)...)
		return steps, nil
	}
	var oldest any // null in the log when nothing lacks, as in the report
	if report.Total.OldestLackingSeconds != nil {
		oldest = *report.Total.OldestLackingSeconds
	}
	slog.Info("dispatch embedqueue: coverage pass", append(changed,
		"items", report.Total.Items, "current", report.Total.Current, "lacking", report.Total.Lacking,
		"failed", report.Total.Failed, "oldestLackingSeconds", oldest)...)
	return steps, nil
}

// recheckCoverage is the coverage loop's later run: the identity steps, then the step that
// records issue sources (recordIssueSources), logged when either changed anything. A failure of
// either is the run's failure, which runCoverage tries again after identityRecheckInterval.
func recheckCoverage(ctx context.Context, deps Deps) (identityRun, error) {
	identity := deps.Embedder.Identity()
	steps, err := runIdentitySteps(ctx, deps, identity)
	if err != nil {
		return steps, err
	}
	var recorded int64
	if err := recordSources(ctx, deps.Store, &recorded); err != nil {
		return steps, err
	}
	if steps.dropped > 0 || steps.readmitted > 0 || recorded > 0 {
		slog.Info("dispatch embedqueue: coverage identity recheck",
			"identity", identity, "foreignVectorsDropped", steps.dropped, "foreignDeadReadmitted", steps.readmitted,
			"issueSourcesRecorded", recorded)
	}
	return steps, nil
}

// runCoverage runs Cover once at start, and the identity steps and the step that records issue
// sources (recordIssueSources) every identityRecheckInterval (jittered) after it, for as long as
// the process runs. Writes reach the queue through their triggers in their own transactions, so
// the rest of the pass - what no trigger saw - has nothing new to find until the next boot.
//
// The identity steps do have something new to find at any moment: a process of the configuration
// before a rolling deploy keeps embedding until it stops, and every vector it commits is one
// this identity must drop. Nothing else would drop it. The scan loop selects only rows whose
// embedded_hash is distinct from content_hash, which such a row's is not, and search compares a
// stored vector only with a query vector of its own identity, so that item would be matched by
// nothing until some later boot's pass. A run that finds no such row is evidence about the
// moment it looked and about no later one, which is why the loop keeps looking rather than
// stopping at the first clean run.
//
// So does the record step. Every edit of an issue's title or spec, and every new text its
// trigger writes, changes the issue's inputs from the ones recorded, and until a run records the
// new inputs the refresh of the issue's state row (search_coverage_issue_refresh) builds and
// hashes its text at each write of those inputs and at each recount that finds the issue stale,
// where recording them only at boot would let that cost grow for as long as the process lives.
//
// What that costs, while there is nothing to do, is activeIdentity's reads - the one
// embedder_active row and the live server processes - and more statements: foreignRows, six
// probes that each read one descent of an index of embeddings, whatever the covered kinds hold,
// and recordIssueSources, a read of each window of coverageStatementRows issues' inputs (the
// latest primary version's id and xmin, never its markdown) and their recorded sources, and an
// insert that builds and hashes the text only of an issue whose inputs are not the recorded ones:
// with nothing to do, none. A run that finds a row of another identity pays two walks per kind on
// top, each a read of every window of the kind's keys and a change of what a window owes, and only
// while such rows remain and this process's embedder holds the active identity.
// Six probes of two indexes of embeddings every ten minutes are the right price for what they buy:
// without them a vector another identity commits after this process's boot pass is matched by no
// search and reached by no scan for as long as this process lives.
//
// A run that skipped the steps because the embedder had not answered runs them again as soon as
// it does (Deps.proven: the queue's first successful embed), not ten minutes later; one that
// skipped them because this process's identity is not the active one has nothing of its own to
// wait for, and looks again on the timer, since the identity it is configured with becomes
// active once no live process carries the one before it. A failed run is logged and tried again
// after identityRecheckInterval, a failed boot pass as the whole pass since it may have failed
// before its later steps: every step is idempotent and safe beside a live write, so nothing is
// lost by waiting. A boot pass whose report alone failed has done every step, so it does not
// fail (coverPass). The context ending returns at once. The wait between runs is a timer on the
// queue's clock (Deps.Clock).
//
// After each pass that succeeded it reports the wait it settles into to a test of this package
// (reportParked).
func runCoverage(ctx context.Context, deps Deps) {
	c := deps.clock()
	pass := coverPass
	for {
		steps, err := pass(ctx, deps)
		var answered <-chan struct{}
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			slog.Error("dispatch embedqueue: coverage pass failed; it runs again later", "error", err, "retryIn", identityRecheckInterval)
		default:
			pass = recheckCoverage
			if steps.skipped && steps.mine {
				answered = deps.proven.answered()
			}
		}
		timer := c.NewTimer(duty.Jittered(identityRecheckInterval))
		deps.reportParked(err, answered)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C():
		case <-answered:
			timer.Stop()
		}
	}
}

// reportParked tells a test of this package (Deps.coverageParked) that the coverage loop has
// settled into its wait after a pass that succeeded, which is what a test waits for to know the
// pass is done, since the loop returns only when the process stops. awaitingAnswer is false for
// the wait that owes nothing until the interval is out, when the loop reads nothing, writes
// nothing and wakes nobody; and true for the wait on the embedder's first answer after a run that
// skipped the identity steps for want of one, made only while that answer has not come, so a test
// that takes it knows the run proved nothing and left the rows it skipped alone. The wait after a
// failed pass is not reported.
func (d Deps) reportParked(err error, answered <-chan struct{}) {
	if d.coverageParked == nil || err != nil {
		return
	}
	select {
	case <-answered:
	default:
		d.coverageParked(answered != nil)
	}
}

// notIndexedKinds is every kind of node meaning search and keyword search hold no row of at
// all, in the order the report lists them, each counted from the table that holds that kind:
// components from components, sessions from the listener's stored session list (route_roster,
// Dispatch's one record of which sessions exist, '[]' when the listener has not answered and no
// row at all before the first answer, so a deployment that resolves none counts 0), a document
// version from artifact_versions (only a document's latest text is indexed, and then as windows
// of its blocks, so no version row is an item of any covered kind), a result from check_results
// and a handoff from handoffs.
//
// Naming them is the point: with the report carrying the covered kinds alone, a reader could
// not tell a kind that is covered with nothing left to embed from one nothing indexes.
//
// kept says whether the coverage counts keep the kind's count. Each kind's is kept but the
// session's: route_roster holds one row whatever the sessions it lists, so the report reads the
// session count (items) from that row itself (coverageReadStatement). The report reads a kept
// kind's one class, which the recount counts in one of two ways. A kind whose table stays small,
// the component, is counted whole by items in one statement (countsGroups): an import replaces a
// source's components, and a source holds at most notes.MaxFiles (1,000) notes, so the table
// does not grow with time. A kind whose table gains a row with each write and keeps it - a
// document's every version, every run's result, every handoff a session writes - names that
// table, whose uuid primary key the recount counts one of 256 fixed ranges at a time into a
// ledger (rowPartKinds, rowPartStatement), so no statement reads the whole table.
var notIndexedKinds = []struct {
	kind, items, table string
	kept               bool
}{
	{kind: "component", items: "(select count(*) from components)", kept: true},
	{kind: "session", items: "coalesce((select jsonb_array_length(sessions) from route_roster), 0)"},
	{kind: "document_version", table: "artifact_versions", kept: true},
	{kind: "result", table: "check_results", kept: true},
	{kind: "handoff", table: "handoffs", kept: true},
}

// notIndexedPositions is each notIndexedKinds kind's place in the report's list, so the rows of
// one statement, whose order no union all promises, land in the order declared above.
var notIndexedPositions = func() map[string]int {
	positions := make(map[string]int, len(notIndexedKinds))
	for position, kind := range notIndexedKinds {
		positions[kind.kind] = position
	}
	return positions
}()

// coverageDeltaBound is how many delta rows (search_coverage_deltas) the report reads at most
// before it refuses with ErrCoverageFoldBehind, and the number the route's message names
// (100,000). The loop runs no fold while its own recount runs, even though another process may
// fold between its part transactions. Keep enough room for writes during one whole pass
// (coverageRecountTimeout) and one fold period, as well as retries after a failed fold.
const coverageDeltaBound = 100000

// CoverageDeltaBound returns the most unfolded delta rows the search coverage report reads.
func CoverageDeltaBound() int { return coverageDeltaBound }

// ErrCoverageNotFilled is what Coverage answers while no fill of the coverage counts has ended
// since the migration that made them (search_coverage_filled holds no row): the counts loop fills
// them in the background after the server listens (RunCounts), and until a fill ends the counts
// hold nothing to answer. The route answers it 503 SEARCH_COVERAGE_NOT_FILLED.
var ErrCoverageNotFilled = errors.New("the search coverage counts are not filled yet")

// ErrCoverageFoldBehind is what Coverage answers when it read more than coverageDeltaBound delta
// rows: the counts are the base rows plus every delta row not yet folded into them, and the report
// refuses rather than read more. The route answers it 503 SEARCH_COVERAGE_FOLD_BEHIND with its
// text, which writes the bound with thousands separators ("100,000").
var ErrCoverageFoldBehind = fmt.Errorf(
	"more than %s rows of writes are not folded into the search coverage counts yet", pgmigrate.Thousands(coverageDeltaBound))

// coverageReadStatement is the report's one statement (coverageRead), so one snapshot and one
// now() answer every count and every age. $1 is the identity, the empty string when none is
// configured, and then no item is current. It reads:
//
//   - search_coverage_filled's one row, by its key: whether a fill has ended
//     (ErrCoverageNotFilled);
//   - every base row (search_coverage_counts) and at most coverageDeltaBound + 1 delta rows
//     (search_coverage_deltas), with how many delta rows it read (ErrCoverageFoldBehind), summed by
//     class: a class is (kind, model, matched, dead), as the counting triggers and the recount
//     write it (migration 20261124011834_search_coverage_counts), model being the empty string
//     where not matched;
//   - for each covered kind, the oldest lacking item, through the first entry of an index: for a
//     window kind, of the unembedded half (windowUnembedded) by kind and not dead, of the embedded
//     half (windowEmbedded) by kind, not dead and each model other than the identity's that one of
//     the kind's live matched classes names, and of the embedded rows that name no model, which are
//     current for no identity; for the issue, the same over search_coverage_issues' two partial
//     indexes, by not dead and by not dead and model;
//   - route_roster's one row, the session count, which no count keeps.
//
// A covered kind's items are the sum of its classes; current, of those matched under the
// identity's model; failed, of the dead ones not current; lacking is computed in Go. A not-indexed
// kind's count is its one class. Each kind's row answers the six columns main's coverage
// statement answered (mainRouteCoverageStatement in this package's tests, the text of
// testdata/main_route_coverage_statement.sql), after two that every row carries: how many delta
// rows the statement read, and whether the counts are filled.
//
// What it reads does not grow with the corpus: a base row for each class, the bounded delta rows,
// one index entry for each probe, and route_roster's row. Under planCoverage's settings no other
// path reads a probe's rows: each orders by the key after its index's equality keys, and the paths
// that would sort or scan the table are off.
var coverageReadStatement = func() string {
	const current = "matched and $1::text <> '' and model = $1::text"
	// otherModels is the earliest wait of probe over each model a live matched class of kind names
	// that is not current: every model when there is no identity, which then holds nothing current.
	otherModels := func(kind, probe string) string {
		return `(select min((` + probe + `)) from classes c
			  where c.kind = '` + kind + `' and c.matched and not c.dead and c.items > 0 and ($1::text = '' or c.model <> $1::text))`
	}
	oldest := map[string]string{
		issueKind: `least(
			(select waited_since from search_coverage_issues where not dead and has_text and not matched order by waited_since limit 1),
			` + otherModels(issueKind, `select waited_since from search_coverage_issues where not dead and model = c.model and has_text and matched order by waited_since limit 1`) + `)`,
	}
	for _, kind := range windowCoverageKinds {
		window := "select pending_since from embeddings where kind = '" + kind + "' and not dead and "
		oldest[kind] = `least(
			(` + window + `(` + windowUnembedded + `) order by pending_since limit 1),
			(` + window + `model is null and (` + windowEmbedded + `) order by pending_since limit 1),
			` + otherModels(kind, window+`model = c.model and (`+windowEmbedded+`) order by pending_since limit 1`) + `)`
	}
	arms := make([]string, 0, len(coverageKinds)+len(notIndexedKinds))
	for _, kind := range coverageKinds {
		arms = append(arms, `select '`+kind+`'::text as kind, true as indexed, coalesce(sum(items), 0)::bigint as items,
			       coalesce(sum(items) filter (where `+current+`), 0)::bigint as current,
			       coalesce(sum(items) filter (where dead and not (`+current+`)), 0)::bigint as failed,
			       floor(extract(epoch from now() - `+oldest[kind]+`))::bigint as oldest
			from classes where kind = '`+kind+`'`)
	}
	for _, kind := range notIndexedKinds {
		items, from := "coalesce(sum(items), 0)", " from classes where kind = '"+kind.kind+"'"
		if !kind.kept {
			items, from = kind.items, ""
		}
		arms = append(arms, "select '"+kind.kind+"'::text, false, ("+items+")::bigint, 0::bigint, 0::bigint, null::bigint"+from)
	}
	return `
		with deltas as (
			select kind, model, matched, dead, items from search_coverage_deltas limit ` + strconv.Itoa(coverageDeltaBound+1) + `
		),
		classes as (
			select kind, model, matched, dead, sum(items)::bigint as items
			from (select kind, model, matched, dead, items from search_coverage_counts
			      union all
			      select kind, model, matched, dead, items from deltas) kept
			group by kind, model, matched, dead
		)
		select (select count(*) from deltas), exists (select 1 from search_coverage_filled where id), counted.*
		from (` + strings.Join(arms, "\n\t\tunion all ") + `) counted`
}()

// coverageStatementTimeout is the statement_timeout Coverage holds its statement to: Postgres ends
// a statement that runs past it, and Coverage answers that as ErrCoverageTimedOut, which the
// route answers 503 SEARCH_COVERAGE_TIMEOUT. 10 s, because it is a third of the 30 s socket
// timeout of the search coverage probe (dispatch://INFRA-1482), so the route answers the probe
// well before the probe gives up; it is below the 15 s the route's slowest answer of a day is
// held to; and the statement it bounds reads a number of rows that does
// not grow with the corpus (coverageRead), so it is reached only by a database that does not
// answer, which is what the 503 is for. A var, not a const, so another package's test can shorten
// it (ShortenCoverageBoundForTest) rather than wait ten seconds out, as endSearchStatementsAt
// shortens search's bound.
var coverageStatementTimeout = 10 * time.Second

// coverageRollbackTimeout bounds Coverage's rollback, which runs after the statement whatever
// happened to it. It is not the statement's bound: it ends a rollback the database will not
// take, so no caller is held by one.
const coverageRollbackTimeout = 2 * time.Second

// ErrCoverageTimedOut is what Coverage answers, wrapped around Postgres's own error, when Postgres
// ended the coverage statement at its bound (coverageStatementTimeout) while the caller still
// waited for it: the statement did not finish, so the counts are unknown, and a later call may
// answer.
var ErrCoverageTimedOut = errors.New("the coverage statement ran past its statement_timeout")

// CoverageStatementTimeout is the bound Coverage holds its statement to, as Go writes a duration
// ("10s"), for the message the route answers ErrCoverageTimedOut with.
func CoverageStatementTimeout() string {
	return coverageStatementTimeout.String()
}

// coverageFailed wraps err, an error of the coverage statement or of the settings planCoverage
// runs under its bound, as Coverage answers it: as ErrCoverageTimedOut as well when Postgres
// ended the statement itself (SQLSTATE 57014, query_canceled) while ctx is still live -
// coverageStatementTimeout's doing, or an operator's pg_cancel_backend, which counted nothing
// either. A caller whose own context ended gets the error of that, not a timeout of the server's.
func coverageFailed(ctx context.Context, err error) error {
	var pgErr *pgconn.PgError
	if ctx.Err() == nil && errors.As(err, &pgErr) && pgErr.Code == "57014" {
		return fmt.Errorf("search coverage: %w: %w", ErrCoverageTimedOut, err)
	}
	return fmt.Errorf("search coverage: %w", err)
}

// coverageSettings are the report's settings: its probes must read their partial indexes rather
// than scan and filter embeddings. Keep them local to the report's transaction. work_mem is a
// ceiling, not an allocation; it also bounds the small aggregate over base and delta classes.
const coverageSettings = `set local enable_seqscan = off; set local enable_sort = off; set local max_parallel_workers_per_gather = 0; set local jit = off; set local work_mem = '128MB'`

// planCoverage sets the report's plan settings. Each oldest-row probe orders by the index key
// after its equality keys and stops at one row. Disabling sequential scans and sorts leaves the
// matching partial index as that probe's path, independent of visibility-map estimates or the
// share of windows whose vectors are current. Index and index-only scans stay enabled.
// Tests and measurements call this same helper before coverageRead.
func planCoverage(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, coverageSettings); err != nil {
		return coverageFailed(ctx, fmt.Errorf("plan the statement: %w", err))
	}
	return nil
}

// Coverage reports how much of what meaning search covers (coverageKinds) has a current vector
// from identity, the configured embedder's (empty when none is configured), and how many items
// each kind it covers nothing of (notIndexedKinds) holds. Its definitions are
// model.SearchCoverageCounts'; Total sums the covered kinds, and its oldest lacking age is
// theirs. An uncovered kind is in no total: it has no vector to be behind on.
//
// It reads the counts the writes keep (coverageRead), in one statement, and never counts an item's
// rows: it answers ErrCoverageNotFilled while no fill has ended, ErrCoverageFoldBehind when more
// than coverageDeltaBound delta rows wait for the fold, and otherwise the counts.
//
// It reads in a read-only transaction whose statement runs under coverageStatementTimeout, and a
// statement Postgres ends at that bound while ctx is live answers ErrCoverageTimedOut
// (coverageFailed). The bound is the server's own so that it ends the statement while its caller
// still waits: the search coverage probe waits 30 s, and a statement ended at 10 s answers it 503
// SEARCH_COVERAGE_TIMEOUT, which says why, where a statement still running when the probe gave up
// would leave it a cut connection and the route a 500. It also holds where the caller's own
// cancel cannot arrive: pgx v5.13 answers a context that ends mid-statement by sending Postgres a
// CancelRequest before it closes the connection (pgconn's asyncClose), but a CancelRequest needs
// a connection of its own, which a saturated server may refuse (the reason api/search.go's
// searchStatementBound bounds search's statements, as searchMeaningScan's comment tells). The
// boot pass reads the report through here too (coverPass), so it is bounded the same way.
// planCoverage then sets, under the bound, the settings the statement runs under, and the
// statement runs. The rollback runs on a context the caller's cancellation does not end, so a
// caller that leaves once the rows are read still hands its connection back to the pool rather
// than pgx destroying it over a rollback it refused to send.
func Coverage(ctx context.Context, database *store.Store, identity string) (model.SearchCoverage, error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return model.SearchCoverage{}, fmt.Errorf("search coverage: %w", err)
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(coverageStatementTimeout)); err != nil {
		return model.SearchCoverage{}, fmt.Errorf("search coverage: bound the statement: %w", err)
	}
	if err := planCoverage(ctx, tx); err != nil {
		return model.SearchCoverage{}, err
	}
	return coverageRead(ctx, tx, identity)
}

// coverageRead runs the report's one statement (coverageReadStatement) for identity in tx, a
// transaction its caller holds and has set as the statement runs under: Coverage's read-only
// transaction, once it has bounded the statement and planCoverage has set its settings, and the
// repeatable-read transaction of a test that compares the answer with main's coverage statements
// at one snapshot. It answers ErrCoverageNotFilled while no fill has ended, ErrCoverageFoldBehind
// when the statement read more than coverageDeltaBound delta rows, and otherwise the report: each
// covered kind's counts with lacking computed here, an oldest lacking age past the statement's
// now() read as 0, each not-indexed kind's items, and the totals.
func coverageRead(ctx context.Context, tx pgx.Tx, identity string) (model.SearchCoverage, error) {
	var report model.SearchCoverage
	if identity != "" {
		place, name := embed.IdentityPlace(identity)
		report.Identity, report.Place, report.Model = &identity, &place, &name
	}
	kinds := map[string]*model.SearchCoverageCounts{
		"issue":          &report.Kinds.Issue,
		"document_block": &report.Kinds.DocumentBlock,
		"comment_block":  &report.Kinds.CommentBlock,
		"message_block":  &report.Kinds.MessageBlock,
		"ask_part":       &report.Kinds.AskPart,
	}
	report.NotIndexed = make([]model.SearchCoverageNotIndexed, len(notIndexedKinds))
	for position, kind := range notIndexedKinds {
		report.NotIndexed[position].Kind = kind.kind
	}
	rows, err := tx.Query(ctx, coverageReadStatement, identity)
	if err != nil {
		return model.SearchCoverage{}, coverageFailed(ctx, err)
	}
	defer rows.Close()
	var deltaRows int64
	var filled bool
	for rows.Next() {
		var kind string
		var indexed bool
		var counts model.SearchCoverageCounts
		if err := rows.Scan(&deltaRows, &filled, &kind, &indexed, &counts.Items, &counts.Current, &counts.Failed, &counts.OldestLackingSeconds); err != nil {
			return model.SearchCoverage{}, coverageFailed(ctx, err)
		}
		if !indexed {
			position, ok := notIndexedPositions[kind]
			if !ok {
				return model.SearchCoverage{}, fmt.Errorf("search coverage: unknown kind %q", kind)
			}
			report.NotIndexed[position].Items = counts.Items
			continue
		}
		counts.Lacking = counts.Items - counts.Current - counts.Failed
		// A row that became pending in a transaction that began after this statement's own
		// carries a pending_since a moment past this statement's now(): it has waited nothing yet.
		if counts.OldestLackingSeconds != nil && *counts.OldestLackingSeconds < 0 {
			*counts.OldestLackingSeconds = 0
		}
		into, ok := kinds[kind]
		if !ok {
			return model.SearchCoverage{}, fmt.Errorf("search coverage: unknown kind %q", kind)
		}
		*into = counts
	}
	if err := rows.Err(); err != nil {
		return model.SearchCoverage{}, coverageFailed(ctx, err)
	}
	switch {
	case !filled:
		return model.SearchCoverage{}, ErrCoverageNotFilled
	case deltaRows > coverageDeltaBound:
		return model.SearchCoverage{}, ErrCoverageFoldBehind
	}
	for _, counts := range kinds {
		report.Total.Items += counts.Items
		report.Total.Current += counts.Current
		report.Total.Lacking += counts.Lacking
		report.Total.Failed += counts.Failed
		if counts.OldestLackingSeconds != nil && (report.Total.OldestLackingSeconds == nil || *counts.OldestLackingSeconds > *report.Total.OldestLackingSeconds) {
			report.Total.OldestLackingSeconds = counts.OldestLackingSeconds
		}
	}
	return report, nil
}
