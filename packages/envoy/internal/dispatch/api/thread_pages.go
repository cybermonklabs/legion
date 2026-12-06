package api

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// threadActivityTime is the UTC layout for both last_activity_at and the time in before.
// Its six fixed fractional digits match the precision of the database sort key. The page
// statements cut times to microseconds, never round them, so a cursor marks the same position
// the reader saw.
const threadActivityTime = "2006-01-02T15:04:05.000000Z"

// threadPage is the position, size, order and filters of an issue's activity page, as parsed by
// parseThreadPage. An absent position means the first page, and empty filters narrow nothing.
type threadPage struct {
	limit  int
	before *threadPosition
	author string
	person string
	// started is order=started: the threads sorted by the time their first entry was written,
	// where order=activity sorts them by their newest entry. asc is dir=asc: the oldest first,
	// where the page is newest first without it.
	started, asc bool
	// q is the words a kept thread holds in one of its entries, and empty without ?q=.
	q string
	// narrow is the values of the route's own key (threadRoute.narrow) the request names, each
	// once and in the order the route lists them, and nil without the key.
	narrow []string
	// rows is replies=row: each thread answers its row's form (threadRowSummary), its newest
	// threadRowReplies replies in place of every reply, with its reply count and its authors.
	rows bool
}

// shaped reports whether the page takes an order, a direction or a filter beyond the ones every
// page took before order=started (dispatch://INFRA-6935, S1 to S7). A page that takes none reads
// through each route's precomputed statement, the same text as before those additions.
func (p threadPage) shaped() bool {
	return p.started || p.asc || p.q != "" || p.narrow != nil
}

// threadPosition is the sort key of one thread under its page's order: at, the time the order
// sorts by (the thread's newest entry under order=activity, its first entry under
// order=started), and its root's UUID, which breaks ties so that a later page can start strictly
// past the previous page. last is the thread's newest entry's time, which its row answers under
// either order; a position parsed from before holds none.
type threadPosition struct {
	at   time.Time
	id   string
	last time.Time
}

// activity formats the thread's last activity, the time its row answers.
func (p threadPosition) activity() string { return p.last.UTC().Format(threadActivityTime) }

// cursor writes before in the canonical form parseThreadPage accepts: the order's time and the
// id. The comment validator hashes this same form so a cached answer belongs to the position it
// was read from.
func (p threadPosition) cursor() string { return p.at.UTC().Format(threadActivityTime) + "," + p.id }

// threadRoute is what one of the three issue thread lists takes beyond the keys every page
// takes: the values its ?person= takes, none where it takes no person filter, and its own
// narrowing key with the values that key takes. A repeatable key is given once for each value
// wanted; any other key is given once. rowReplies is where a row of the route holds its replies,
// as replies=row's sentence names it (threadRowDescription).
type threadRoute struct {
	people     []string
	narrow     string
	values     []string
	repeatable bool
	rowReplies string
}

// The three routes' own keys (dispatch://INFRA-6935, S2 to S4): the comments route's ?on_text=,
// true for the threads on text and false for the others (commentOnText); the messages route's
// ?target=, agent for the threads whose root targets an agent and none for the threads whose
// root targets nobody; and the asks route's ?kind=, the kinds the ask card names (askKinds).
var (
	commentThreadRoute = threadRoute{people: []string{"in"}, narrow: "on_text", values: []string{"true", "false"}, rowReplies: "the row's replies"}
	messageThreadRoute = threadRoute{people: []string{"in", "none"}, narrow: "target", values: []string{"agent", "none"}, rowReplies: "the row's replies"}
	askThreadRoute     = threadRoute{narrow: "kind", values: []string{"question", "approval", "decision"}, repeatable: true, rowReplies: "the replies of the row's thread, with ?thread=1,"}
)

// pageKeys are the keys a page takes besides order, in the order a refusal checks them.
func (r threadRoute) pageKeys() []string {
	return []string{"limit", "before", "author", "person", "q", "dir", "replies", r.narrow}
}

// parseThreadPage reads the query shared by the three issue thread lists, with the route's own
// person values and narrowing key (threadRoute). Without order or any page parameter, nil leaves
// the existing list unchanged. Page parameters require order, activity or started, because the
// list's oldest-first order has no cursor.
//
// A repeated key does not name one value, but for a repeatable key of the route. A non-integer or
// out-of-range limit does not name a supported size. A before that cannot round-trip as a UTC
// time and lower-case UUID does not mark a position this API wrote. An empty author or q must not
// silently disable its filter, and a q past contracts.SearchQueryMax UTF-16 units is longer than
// any search this API reads. A value a route does not take is refused, so a route never ignores
// one it cannot answer.
func parseThreadPage(query url.Values, route threadRoute) (*threadPage, error) {
	invalid := func(key string) error {
		return errorf(apicode.InvalidQuery, "%s must be %s", key, threadPageValues(key, route))
	}
	keys := route.pageKeys()
	for _, key := range append([]string{"order"}, keys...) {
		if len(query[key]) > 1 && !(route.repeatable && key == route.narrow) {
			return nil, invalid(key)
		}
	}
	if !query.Has("order") {
		for _, key := range keys {
			if !query.Has(key) {
				continue
			}
			if key == "person" && len(route.people) == 0 {
				return nil, invalid(key)
			}
			return nil, errorf(apicode.InvalidQuery, "%s must be absent without order; with it, %s", key, threadPageValues(key, route))
		}
		return nil, nil
	}
	p := &threadPage{limit: contracts.DefaultThreadPageLimit, author: query.Get("author"), person: query.Get("person")}
	switch query.Get("order") {
	case "activity":
	case "started":
		p.started = true
	default:
		return nil, invalid("order")
	}
	if limit, present, valid := parseQueryInt(query, "limit", 1, contracts.MaxThreadPageLimit); present {
		if !valid {
			return nil, invalid("limit")
		}
		p.limit = limit
	}
	if query.Has("before") {
		pos, valid := parseThreadPosition(query.Get("before"))
		if !valid {
			return nil, invalid("before")
		}
		p.before = &pos
	}
	if query.Has("author") && p.author == "" {
		return nil, invalid("author")
	}
	if query.Has("person") && !slices.Contains(route.people, p.person) {
		return nil, invalid("person")
	}
	if query.Has("q") {
		p.q = query.Get("q")
		if strings.TrimSpace(p.q) == "" || itemblocks.Units16(p.q) > contracts.SearchQueryMax {
			return nil, invalid("q")
		}
	}
	switch query.Get("dir") {
	case "desc":
	case "asc":
		p.asc = true
	default:
		if query.Has("dir") {
			return nil, invalid("dir")
		}
	}
	if query.Has("replies") {
		if query.Get("replies") != "row" {
			return nil, invalid("replies")
		}
		p.rows = true
	}
	if given := query[route.narrow]; len(given) > 0 {
		for _, value := range given {
			if !slices.Contains(route.values, value) {
				return nil, invalid(route.narrow)
			}
		}
		for _, value := range route.values {
			if slices.Contains(given, value) {
				p.narrow = append(p.narrow, value)
			}
		}
	}
	return p, nil
}

// parseThreadPosition reads a position this API wrote, a thread page's before or a thread read's
// replies_before: a UTC time with six fractional digits and Z, a comma and a lower-case UUID,
// which round-trips through threadPosition.cursor unchanged. valid is false for anything else.
func parseThreadPosition(value string) (pos threadPosition, valid bool) {
	at, id, _ := strings.Cut(value, ",")
	stamp, timeErr := time.Parse(threadActivityTime, at)
	parsed, idErr := uuid.Parse(id)
	pos = threadPosition{at: stamp, id: parsed.String()}
	return pos, timeErr == nil && idErr == nil && pos.cursor() == value
}

// threadPageFixedValues are the values each page parameter takes that is the same on every
// route, as a refusal names them, so they are written once.
var threadPageFixedValues = map[string]string{
	"order":   "activity or started",
	"limit":   fmt.Sprintf("one integer from 1 to %d", contracts.MaxThreadPageLimit),
	"before":  "one position: a UTC timestamp with six fractional digits and Z, a comma, and a lower-case UUID",
	"author":  "one non-empty login or session ID",
	"q":       fmt.Sprintf("one non-empty search of at most %d characters", contracts.SearchQueryMax),
	"dir":     "one value: asc or desc",
	"replies": "one value: row",
}

// threadPageValues is the values key takes on route, as a refusal of key names them. Only a
// refusal calls it, so an answered page builds no text.
func threadPageValues(key string, route threadRoute) string {
	switch key {
	case "person":
		if len(route.people) == 0 {
			return "absent (this route does not take a person filter)"
		}
		return "one value: " + strings.Join(route.people, " or ")
	case route.narrow:
		if route.repeatable {
			return "one of " + joinOr(route.values) + ", given once for each value wanted"
		}
		return "one value: " + joinOr(route.values)
	}
	return threadPageFixedValues[key]
}

// joinOr writes values as a person lists alternatives: "a or b", "a, b or c".
func joinOr(values []string) string {
	if len(values) < 2 {
		return strings.Join(values, "")
	}
	return strings.Join(values[:len(values)-1], ", ") + " or " + values[len(values)-1]
}

// selectThreadPage is the final select shared by the three page statements, in the page's order.
// It seeks past before, then sorts by the order's time and the UUID, newest and largest first, or
// oldest and smallest first under dir=asc. Under order=activity the order's time is the thread's
// last_activity_at; under order=started it is the started_at the statement's threads carry, which
// the select answers after the count. The window counts the filtered threads after that position
// before the limit, so selectThreads computes remaining without a second read that could see a
// different set. The zero page writes the select every page read before order=started.
func selectThreadPage(page threadPage) string {
	key, columns := "last_activity_at", "id::text, last_activity_at, count(*) over ()"
	if page.started {
		key, columns = "started_at", columns+", started_at"
	}
	seek, direction := "<", "desc"
	if page.asc {
		seek, direction = ">", "asc"
	}
	return `
 select ` + columns + `
 from threads
 where $3::timestamptz is null or (` + key + `, id) ` + seek + ` ($3, $4::uuid)
 order by ` + key + ` ` + direction + `, id ` + direction + `
 limit $5`
}

// args binds the common parameters in the order the page statements expect. Both cursor
// parameters are null on the first page, which disables the position filter.
func (p threadPage) args(key string) []any {
	var at, id any
	if p.before != nil {
		at, id = p.before.at, p.before.id
	}
	return []any{key, p.author, at, id, p.limit}
}

// selectedThreads is the ordered result of one page statement. The three page readers use
// ids to batch their follow-up reads and positions to keep the selected activity times.
type selectedThreads struct {
	positions []threadPosition
	before    *string
	remaining int
}

// ids are the selected threads' ids in page order, read from positions.
func (s selectedThreads) ids() []string {
	ids := make([]string, len(s.positions))
	for i, pos := range s.positions {
		ids[i] = pos.id
	}
	return ids
}

// selectThreads reads the page's positions and subtracts the selected rows from the window
// count. It gives the last row's cursor only when another row follows. A full page can still
// be the last one, so its length alone does not determine whether it has a cursor. started says
// the statement's select answers started_at after the count (selectThreadPage), the time the
// cursor then carries.
func selectThreads(ctx context.Context, q queryer, started bool, statement string, args ...any) (selectedThreads, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return selectedThreads{}, err
	}
	defer rows.Close()
	var result selectedThreads
	var total int
	for rows.Next() {
		var pos threadPosition
		if started {
			err = rows.Scan(&pos.id, &pos.last, &total, &pos.at)
		} else {
			err = rows.Scan(&pos.id, &pos.last, &total)
			pos.at = pos.last
		}
		if err != nil {
			return selectedThreads{}, err
		}
		result.positions = append(result.positions, pos)
	}
	if err := rows.Err(); err != nil {
		return selectedThreads{}, err
	}
	result.remaining = total - len(result.positions)
	if result.remaining > 0 {
		result.before = new(result.positions[len(result.positions)-1].cursor())
	}
	return result, nil
}

// threadSearchMatches is the predicate an entry's search vector, column, meets when the entry
// holds the page's q, bound at $param and read as websearch_to_tsquery reads a person's words
// (the phrase, OR and -word forms) under the 'english' configuration every search column is
// kept in (migration 0087's triggers). The query is a scalar subquery, so a statement computes
// it once and not once for each entry, and a GIN index on the vector can take the predicate as
// its condition.
func threadSearchMatches(column string, param int) string {
	return fmt.Sprintf("%s @@ (select websearch_to_tsquery('english', $%d::text))", column, param)
}

// threadAuthorMatches is the predicate all three page statements use for an entry's actor.
// User logins match without regard to case, as they do in user_threads. Session IDs match
// exactly, even if one happens to spell a person's login.
func threadAuthorMatches(actor string) string {
	return fmt.Sprintf(`(case %[1]s->>'kind'
  when 'user' then user_threads_login(%[1]s->>'id') = user_threads_login($2)
  when 'session' then %[1]s->>'id' = $2
  else false end)`, actor)
}

// threadRowReplies is how many of a thread's newest replies its row holds under replies=row
// (dispatch://INFRA-6935, S9): the most replies an opened thread shows before a press, its two
// newest and the unread among its newest five (content U3, MOST_SHOWN in
// packages/dispatch/web/src/features/threads/thread-layout.ts).
const threadRowReplies = 5

// threadRowSummary is what a row of a thread page answers beside its replies under replies=row
// (dispatch://INFRA-6935, S9), and what a list row and a page row without it never carry: how
// many replies the thread holds, of which the row holds the newest threadRowReplies, and each
// actor who wrote an entry of the thread, once, in the order of their first entry, as its kind
// and its id. Both are pointers or lists with omitempty, so a page read without replies=row
// answers byte for byte what it answered before them (root R33).
type threadRowSummary struct {
	ReplyCount *int          `json:"reply_count,omitempty"`
	Authors    []model.Actor `json:"authors,omitempty"`
}

// threadEntry is one entry of a thread as a row's summary reads it: the thread it is an entry
// of, whether it is a reply (an ask's answer and resolution and every thread's first entry are
// not), who wrote it, when, and its id where it is a reply.
type threadEntry struct {
	thread string
	reply  bool
	author model.Actor
	at     time.Time
	id     string
}

// summarizeThreadRows reads entries, every entry of the threads of one page in any order, into
// each thread's row summary and the ids of its newest threadRowReplies replies, oldest first,
// the replies its row holds. Entries of one time keep the order they came in, the order of the
// statements that read them (created_at, then id).
func summarizeThreadRows(entries []threadEntry) (map[string]threadRowSummary, map[string][]string) {
	slices.SortStableFunc(entries, func(a, b threadEntry) int { return a.at.Compare(b.at) })
	summaries := make(map[string]threadRowSummary)
	replies := make(map[string][]string)
	written := make(map[string]bool)
	for _, entry := range entries {
		summary, held := summaries[entry.thread]
		if !held {
			summary.ReplyCount = new(int)
		}
		if writer := entry.thread + "\x00" + entry.author.Kind + "\x00" + entry.author.ID; !written[writer] {
			written[writer] = true
			summary.Authors = append(summary.Authors, model.Actor{Kind: entry.author.Kind, ID: entry.author.ID})
		}
		if entry.reply {
			*summary.ReplyCount++
			replies[entry.thread] = append(replies[entry.thread], entry.id)
		}
		summaries[entry.thread] = summary
	}
	for thread, ids := range replies {
		replies[thread] = ids[max(0, len(ids)-threadRowReplies):]
	}
	return summaries, replies
}

// scanThreadEntries reads the rows of a statement that answers, for each entry, its thread's id,
// whether it is a reply, its author's kind and id, its time and its id, in that order.
func scanThreadEntries(ctx context.Context, q queryer, statement string, args ...any) ([]threadEntry, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (threadEntry, error) {
		var entry threadEntry
		err := row.Scan(&entry.thread, &entry.reply, &entry.author.Kind, &entry.author.ID, &entry.at, &entry.id)
		return entry, err
	})
}

// pickedReplies is every id picked holds, thread by thread, in no particular order.
func pickedReplies(picked map[string][]string) []string {
	var ids []string
	for _, replies := range picked {
		ids = append(ids, replies...)
	}
	return ids
}

// commentThreadRow groups the root and replies from the existing flat list, shaped as that
// list shapes them and with replies oldest first, in commentRead's members, and adds
// last_activity_at for the thread. Under replies=row it holds the newest replies alone and its
// summary (threadRowSummary). It names commentRead's two members rather than embedding it, so
// that what a read of one thread answers beside them under replies_limit (replyWindowAnswer) is
// no member of a row.
type commentThreadRow struct {
	Comment shapedComment   `json:"comment"`
	Replies []shapedComment `json:"replies"`
	threadRowSummary
	LastActivityAt string `json:"last_activity_at"`
}

// commentThreadPage is the issue comment route's activity answer. Its before and remaining
// refer to threads, not the individual comments and replies.
type commentThreadPage struct {
	Threads   []commentThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

// commentThreadPageQuery selects a page of root IDs for readCommentThreadPage: the statement of a
// page that takes none of the additions threadPage.shaped names (commentThreadPageStatement).
var commentThreadPageQuery = commentThreadPageStatement(threadPage{})

// commentOnText is the predicate a comment of a thread on text meets: the thread's root is
// anchored, or the comment is a reply that stores a quote. The stored quote keeps the thread on
// text even when the reply's read hides the deleted parent's words. A thread is on text when one
// of its comments meets it, for ?person=in and for ?on_text= alike.
const commentOnText = `(reply_to is null and anchor is not null) or replies_to_quote is not null`

// commentThreadPageStatement selects a page of root IDs for readCommentThreadPage, in page's
// order and under its filters. Writers flatten reply_to to the root, so grouping needs no walk.
// Ask comments belong to their ask, and a group without its own root is not a comment thread.
//
// Creation times decide activity, including deleted entries but not edits, and a thread starts
// at its root's creation. The author filter can match any entry, but artifact matches the root's
// anchor so replies stay in the thread. The person filter admits a user entry or a thread on
// text (commentOnText), and ?on_text= keeps the threads on text (true) or the others (false).
//
// ?q= ($8) keeps the threads one of whose comments holds the words: the statement narrows the
// issue's comments to those threads before it groups them, through the set of threads whose
// comments match, which the GIN index comments_search can read beside comments_issue_created,
// so a search costs no read of every comment's vector.
func commentThreadPageStatement(page threadPage) string {
	var columns, search, onText string
	if page.started {
		columns = ", max(created_at) filter (where reply_to is null) as started_at"
	}
	if page.q != "" {
		search = `
   and coalesce(reply_to, id) in (select coalesce(reply_to, id) from comments
    where issue_key = $1 and ask_id is null and ` + threadSearchMatches("search", 8) + `)`
	}
	if len(page.narrow) == 1 {
		switch page.narrow[0] {
		case "true":
			onText = "\n   and bool_or(" + commentOnText + ")"
		case "false":
			onText = "\n   and not bool_or(" + commentOnText + ")"
		}
	}
	return `
 with threads as (
  select coalesce(reply_to, id) as id, max(created_at) as last_activity_at` + columns + `
  from comments
  where issue_key = $1 and ask_id is null` + search + `
  group by coalesce(reply_to, id)
  having bool_or(reply_to is null)
   and ($2 = '' or bool_or(` + threadAuthorMatches("author") + `))
   and ($6 = '' or bool_or(reply_to is null and anchor->>'artifact_id' = $6))
   and ($7 = '' or bool_or(author->>'kind' = 'user' or
    ` + commentOnText + `))` + onText + `
 )` + selectThreadPage(page)
}

// commentThreadEntriesQuery is every comment of the threads $1 names, light: each one's thread,
// whether it is a reply, its author's kind and id, its time and its id, oldest first, the entries
// a row's summary reads under replies=row (summarizeThreadRows) before the page reads whole the
// comments its rows hold.
const commentThreadEntriesQuery = `select coalesce(reply_to, id)::text, reply_to is not null,
  coalesce(author->>'kind', ''), coalesce(author->>'id', ''), created_at, id::text
  from comments where (id = any($1::uuid[]) or reply_to = any($1::uuid[]))
   and issue_key = $2 and ask_id is null
  order by created_at, id`

// readCommentThreadPage builds only the threads selected by commentThreadPageStatement. Like the
// kept list in answerCommentList, it reads as everyReader so a cached answer cannot expose
// a reply block reserved for one caller. Each anchored comment's anchor carries block_deleted,
// read in the statement that reads the page's comments (anchorBlockDeletedOf). Under replies=row
// it reads the page's entries light first (commentThreadEntriesQuery), and then whole only each
// thread's first comment and its newest replies (summarizeThreadRows).
func (s *server) readCommentThreadPage(ctx context.Context, key, artifact string, page threadPage, trees bool) (commentThreadPage, error) {
	pool := s.deps.Store.Pool
	statement, args := commentThreadPageQuery, append(page.args(key), artifact, page.person)
	if page.shaped() {
		statement = commentThreadPageStatement(page)
	}
	if page.q != "" {
		args = append(args, page.q)
	}
	selected, err := selectThreads(ctx, pool, page.started, statement, args...)
	if err != nil {
		return commentThreadPage{}, err
	}
	result := commentThreadPage{Threads: make([]commentThreadRow, len(selected.positions)), Before: selected.before, Remaining: selected.remaining}
	if len(selected.positions) == 0 {
		return result, nil
	}
	commentsRead := `select ` + commentColumns + `, ` + anchorBlockDeletedOf("comments") + `
  from comments where (id = any($1::uuid[]) or reply_to = any($1::uuid[]))
   and issue_key = $2 and ask_id is null
  order by created_at, id`
	readArgs := []any{selected.ids(), key}
	var summaries map[string]threadRowSummary
	if page.rows {
		entries, err := scanThreadEntries(ctx, pool, commentThreadEntriesQuery, selected.ids(), key)
		if err != nil {
			return commentThreadPage{}, err
		}
		var picked map[string][]string
		summaries, picked = summarizeThreadRows(entries)
		commentsRead = `select ` + commentColumns + `, ` + anchorBlockDeletedOf("comments") + `
  from comments where id = any($1::uuid[]) and issue_key = $2 and ask_id is null
  order by created_at, id`
		readArgs = []any{append(selected.ids(), pickedReplies(picked)...), key}
	}
	rows, err := pool.Query(ctx, commentsRead, readArgs...)
	if err != nil {
		return commentThreadPage{}, err
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanBlockDeletedComment(row) })
	if err != nil {
		return commentThreadPage{}, err
	}
	comments, err = s.hydrateCommentSideTables(ctx, pool, everyReader, comments)
	if err != nil {
		return commentThreadPage{}, err
	}
	indexes := make(map[string]int, len(selected.positions))
	for i, pos := range selected.positions {
		indexes[pos.id] = i
		result.Threads[i] = commentThreadRow{Replies: []shapedComment{}, threadRowSummary: summaries[pos.id], LastActivityAt: pos.activity()}
	}
	reader := s.readDisplayTrees(ctx, trees)
	reads := shapedComments(comments, reader)
	// Resolve the trees before copying shaped comments into their threads.
	reader.resolve()
	for _, read := range reads {
		if read.ReplyTo == nil {
			result.Threads[indexes[read.ID]].Comment = read
		} else {
			thread := &result.Threads[indexes[*read.ReplyTo]]
			thread.Replies = append(thread.Replies, read)
		}
	}
	return result, nil
}

// messageThreadRow is the existing issue message list row with last_activity_at added, and
// under replies=row its newest replies alone with its summary (threadRowSummary). It names
// messageRead's members rather than embedding it, as commentThreadRow names commentRead's.
type messageThreadRow struct {
	Message shapedMessage   `json:"message"`
	Replies []shapedMessage `json:"replies"`
	threadRowSummary
	LastActivityAt string `json:"last_activity_at"`
}

// messageThreadPage is what listIssueMessages answers for order=activity. Its cursor and
// count refer to the filtered roots, not their replies.
type messageThreadPage struct {
	Threads   []messageThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

// messageThreadPageQuery selects roots and their activity for readMessageThreadPage: the
// statement of a page that takes none of the additions threadPage.shaped names
// (messageThreadPageStatement).
var messageThreadPageQuery = messageThreadPageStatement(threadPage{})

// messageThreadPageStatement selects roots and their activity for readMessageThreadPage, in
// page's order and under its filters. A thread includes replies at every depth. Any entry can
// match author or supply a person's participation. Creation times decide activity, including
// deleted entries but not edits, and a thread starts at its root's creation.
//
// Under person=in, a user entry or an untargeted root qualifies. Under person=none, the root
// must target a role or session and no entry may be by a user. Both filters exclude roots by
// the issue project's daemon from the walk's seed, so even a person's reply cannot bring
// them back. Without person, the daemon is an ordinary author. ?target=agent keeps the roots
// that target a role or a session, the only targets a message takes (validateMessageDelivery),
// and ?target=none the roots that target nobody, both before the walk.
//
// ?q= ($8) keeps the threads one of whose entries holds the words: each entry of the walk carries
// whether its own vector matches, and the thread keeps when one does.
func messageThreadPageStatement(page threadPage) string {
	var hitColumn, rootHit, replyHit, target, columns string
	having := `$2 = '' or bool_or(` + threadAuthorMatches("author") + `)`
	if page.q != "" {
		hitColumn = ", " + threadSearchMatches("search", 8) + " as hit"
		rootHit = ", hit"
		replyHit = ", " + threadSearchMatches("m.search", 8)
		having = "(" + having + ") and bool_or(hit)"
	}
	if len(page.narrow) == 1 {
		switch page.narrow[0] {
		case "agent":
			target = "\n   and target is not null"
		case "none":
			target = "\n   and target is null"
		}
	}
	if page.started {
		columns = ", r.created_at as started_at"
	}
	return `
 with recursive roots as (
  select id, author, created_at, target` + hitColumn + `
  from messages
  where issue_key = $1 and in_reply_to is null
   and ($6 = '' or not (author->>'kind' = 'session' and author->>'id' = $7))` + target + `
 ), entries as (
  select id as root_id, id, author, created_at` + rootHit + ` from roots
  union all
  select e.root_id, m.id, m.author, m.created_at` + replyHit + `
  from entries e join messages m on m.in_reply_to = e.id
 ), activity as (
  select root_id as id, max(created_at) as last_activity_at, bool_or(author->>'kind' = 'user') as has_person
  from entries group by root_id
  having ` + having + `
 ), threads as (
  select a.id, a.last_activity_at` + columns + ` from activity a join roots r on r.id = a.id
  where $6 = ''
   or ($6 = 'in' and (a.has_person or r.target is null))
   or ($6 = 'none' and not a.has_person and r.target is not null)
 )` + selectThreadPage(page)
}

// messageThreadEntriesQuery is every message under each root $1 names, at any depth, light: its
// root's id, that it is a reply, its author's kind and id, its time and its id, oldest first,
// the entries a row's summary reads under replies=row beside each root's own.
const messageThreadEntriesQuery = `
		with recursive replies as (
			select id, author, created_at, in_reply_to as seed_id
			from messages where in_reply_to = any($1::uuid[])
			union all
			select m.id, m.author, m.created_at, r.seed_id
			from messages m join replies r on m.in_reply_to = r.id
		)
		select seed_id::text, true, coalesce(author->>'kind', ''), coalesce(author->>'id', ''), created_at, id::text
		from replies
		order by created_at, id`

// readMessageThreadPage selects roots first, then uses hydrateMessageThreads as the list
// does. This limits body and display tree work to the chosen threads. Under replies=row it walks
// the roots' replies light (messageThreadEntriesQuery) and reads whole only each root's newest
// replies (summarizeThreadRows).
func (s *server) readMessageThreadPage(ctx context.Context, who model.Actor, key string, page threadPage, trees bool) (messageThreadPage, error) {
	pool := s.deps.Store.Pool
	statement, args := messageThreadPageQuery, append(page.args(key), page.person, legionDaemonSessionOf(key))
	if page.shaped() {
		statement = messageThreadPageStatement(page)
	}
	if page.q != "" {
		args = append(args, page.q)
	}
	selected, err := selectThreads(ctx, pool, page.started, statement, args...)
	if err != nil {
		return messageThreadPage{}, err
	}
	result := messageThreadPage{Threads: make([]messageThreadRow, 0, len(selected.positions)), Before: selected.before, Remaining: selected.remaining}
	if len(selected.positions) == 0 {
		return result, nil
	}
	rows, err := pool.Query(ctx, `select `+messageColumns+`
  from unnest($1::uuid[]) with ordinality picked(thread_id, pos)
  join messages on id = picked.thread_id order by picked.pos`, selected.ids())
	if err != nil {
		return messageThreadPage{}, err
	}
	roots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Message, error) { return scanMessage(row) })
	if err != nil {
		return messageThreadPage{}, err
	}
	var reads []messageRead
	var summaries map[string]threadRowSummary
	if page.rows {
		reads, summaries, err = s.messageThreadRows(ctx, who, roots, trees)
	} else {
		reads, err = s.hydrateMessageThreads(ctx, who, roots, trees)
	}
	if err != nil {
		return messageThreadPage{}, err
	}
	for i, read := range reads {
		result.Threads = append(result.Threads, messageThreadRow{
			Message: read.Message, Replies: read.Replies,
			threadRowSummary: summaries[read.Message.ID], LastActivityAt: selected.positions[i].activity(),
		})
	}
	return result, nil
}

// messageThreadRows is each root as replies=row answers its thread: the root with its
// deliveries, its newest threadRowReplies replies with theirs, read whole and shaped as
// hydrateMessageThreads shapes a thread, and each root's summary, from one light walk of every
// reply (messageThreadEntriesQuery).
func (s *server) messageThreadRows(ctx context.Context, who model.Actor, roots []model.Message, trees bool) ([]messageRead, map[string]threadRowSummary, error) {
	pool := s.deps.Store.Pool
	rootIDs := make([]string, len(roots))
	entries := make([]threadEntry, len(roots))
	for index, root := range roots {
		rootIDs[index] = root.ID
		entries[index] = threadEntry{thread: root.ID, author: root.Author, at: root.CreatedAt}
	}
	replies, err := scanThreadEntries(ctx, pool, messageThreadEntriesQuery, rootIDs)
	if err != nil {
		return nil, nil, err
	}
	summaries, picked := summarizeThreadRows(append(entries, replies...))
	threadOf := make(map[string]string)
	for thread, ids := range picked {
		for _, id := range ids {
			threadOf[id] = thread
		}
	}
	messages, err := s.loadMessagesByID(ctx, pool, pickedReplies(picked))
	if err != nil {
		return nil, nil, err
	}
	chains := make(map[string][]model.Message, len(roots))
	for _, id := range rootIDs {
		chains[id] = []model.Message{}
	}
	for _, message := range messages {
		chains[threadOf[message.ID]] = append(chains[threadOf[message.ID]], message)
	}
	deliveries, err := s.hydrateMessageThreadParts(ctx, who, roots, rootIDs, chains)
	if err != nil {
		return nil, nil, err
	}
	return s.shapeMessageThreads(ctx, roots, deliveries, chains, trees), summaries, nil
}

// askThreadRow is the existing issue ask list row, including thread when requested, with
// last_activity_at added, and under replies=row its summary (threadRowSummary), its thread
// holding the newest replies alone.
type askThreadRow struct {
	issueAskRow
	threadRowSummary
	LastActivityAt string `json:"last_activity_at"`
}

// askThreadPage is what listIssueAsks answers for order=activity. Its cursor and remaining
// count refer to asks matching the filters.
type askThreadPage struct {
	Threads   []askThreadRow `json:"threads"`
	Before    *string        `json:"before"`
	Remaining int            `json:"remaining"`
}

// askThreadPageQueryAll, askThreadPageQueryOpen, askThreadPageQueryAnswered and
// askThreadPageQueryResolved select asks for readAskThreadPage, one statement per state, for a
// page that takes none of the additions threadPage.shaped names (askThreadPageStatement).
// askThreadRowsQuery reads the selected asks as the list reads them, in page order.
var (
	askThreadPageQueryAll      = askThreadPageStatement(askThreadStateFilter("all"), threadPage{})
	askThreadPageQueryOpen     = askThreadPageStatement(askThreadStateFilter("open"), threadPage{})
	askThreadPageQueryAnswered = askThreadPageStatement(askThreadStateFilter("answered"), threadPage{})
	askThreadPageQueryResolved = askThreadPageStatement(askThreadStateFilter("resolved"), threadPage{})
	askThreadRowsQuery         = `select ` + askReadColumns + ` ` + askReadFrom + `
  join unnest($1::uuid[]) with ordinality picked(thread_id, pos) on a.id = picked.thread_id
  order by picked.pos`
)

// askThreadStateFilter is the literal condition on the state the ask's node holds that state,
// one of parseAskListState's values, names: nothing for all.
func askThreadStateFilter(state string) string {
	if state == "all" {
		return ""
	}
	return " and " + askNodeStateOf("a") + " = '" + state + "'"
}

// askKinds are the conditions ?kind= names on the ask aliased a, one per kind the ask card draws
// (askKind, packages/dispatch/web/src/features/inbox/AskFrameHead.tsx): an approval request is an
// ask of kind approval; a decision is any other ask that carries both block_id and the document
// of that block (isDecisionAsk, web/src/features/inbox/ask-decision.ts), a question written as a
// document's decision block; and a question is every other ask. block_artifact_id references
// artifacts with no cascade, so an ask that carries it carries the document the card reads.
var askKinds = map[string]string{
	"question": "a.kind <> 'approval' and (a.block_id is null or a.block_artifact_id is null)",
	"approval": "a.kind = 'approval'",
	"decision": "a.kind <> 'approval' and a.block_id is not null and a.block_artifact_id is not null",
}

// askKindFilter is the condition that keeps the asks of kinds, ?kind='s values (askKinds), and
// nothing where kinds is empty.
func askKindFilter(kinds []string) string {
	if len(kinds) == 0 {
		return ""
	}
	conditions := make([]string, len(kinds))
	for i, kind := range kinds {
		conditions[i] = "(" + askKinds[kind] + ")"
	}
	return " and (" + strings.Join(conditions, " or ") + ")"
}

// askThreadPageStatement is the ask page statement narrowed by stateFilter, a literal condition
// on the state the ask's node holds or nothing (askThreadStateFilter), in page's order and under
// its filters. The ask, its ask_id comments, its current answer and its current resolution are
// the thread's entries. Each can match the author and decide the newest activity, and the thread
// starts at the ask's creation. The answer names a login and the resolution names an actor.
// Replaced answers and resolutions count for neither filter nor sort.
//
// The state, the answer and the resolution are the ones the ask's node holds, as the list reads
// them (askNodeStateOf, askNodeAnsweredAtTextOf, askNodeAnswererOf, askNodeResolutionOf): every
// read of an answer reads the node (R3). The state is written in as a literal, one statement per
// state, as the list's are (listIssueAsksQueryOpen); no index of asks holds the node's state, so
// the page reaches the issue's asks through asks_issue_key and filters each by its node. The
// answer and resolution times are cut as text before the timestamptz cast, which would otherwise
// round them and move the cursor away from the entry's time at microsecond precision.
//
// ?kind= keeps the asks of the kinds it names (askKindFilter). ?q= ($6) keeps the asks whose own
// vector, over the question, its options and its answer, or one of whose comments' vectors holds
// the words.
func askThreadPageStatement(stateFilter string, page threadPage) string {
	resolution := `(` + askNodeResolutionOf("a") + `)`
	having := `$2 = '' or ` + threadAuthorMatches("a.author") + `
   or bool_or(` + threadAuthorMatches("c.author") + `)
   or user_threads_login(` + askNodeAnswererOf("a") + `) = user_threads_login($2)
   or ` + threadAuthorMatches("("+resolution+"->'actor')")
	if page.q != "" {
		having = "(" + having + `)
   and (` + threadSearchMatches("a.search", 6) + ` or bool_or(` + threadSearchMatches("c.search", 6) + `))`
	}
	columns := ""
	if page.started {
		columns = ", a.created_at as started_at"
	}
	return `
 with threads as (
  select a.id, greatest(a.created_at, max(c.created_at),
   regexp_replace(` + askNodeAnsweredAtTextOf("a") + `, '(\.\d{6})\d+', '\1')::timestamptz,
   regexp_replace(` + resolution + `->>'at', '(\.\d{6})\d+', '\1')::timestamptz
  ) as last_activity_at` + columns + `
  from asks a left join comments c on c.ask_id = a.id
  where a.issue_key = $1` + stateFilter + askKindFilter(page.narrow) + `
  group by a.id
  having ` + having + `
 )` + selectThreadPage(page)
}

// askThreadEntriesQuery is every comment of each ask $1 names, by the walk the ask's thread is
// read by (inboxAskReplyChainsQuery), light: its ask's id, that it is a reply, its author's kind
// and id, its time and its id, oldest first, the entries a row's summary reads under replies=row
// beside the ask's own, its answer's and its resolution's.
const askThreadEntriesQuery = `
		with recursive replies as (
			select c.ask_id as thread_id, c.id, c.author, c.created_at
			from comments c
			where c.ask_id = any($1::uuid[])
			union
			select r.thread_id, c.id, c.author, c.created_at
			from comments c join replies r on c.reply_to = r.id
		)
		select thread_id::text, true, coalesce(author->>'kind', ''), coalesce(author->>'id', ''), created_at, id::text
		from replies
		order by created_at, id`

// readAskThreadPage selects the asks before loading their details and uses the list's row
// builder, so thread=1 costs one set of batched reads over the page, not a fetch per ask. Under
// replies=row each row carries its summary, and its thread holds the newest replies alone
// (askThreadRows).
func (s *server) readAskThreadPage(ctx context.Context, who model.Actor, key, state string, page threadPage, withThread, trees bool) (askThreadPage, error) {
	var statement string
	switch {
	case page.shaped():
		statement = askThreadPageStatement(askThreadStateFilter(state), page)
	case state == "open":
		statement = askThreadPageQueryOpen
	case state == "answered":
		statement = askThreadPageQueryAnswered
	case state == "resolved":
		statement = askThreadPageQueryResolved
	default:
		statement = askThreadPageQueryAll
	}
	args := page.args(key)
	if page.q != "" {
		args = append(args, page.q)
	}
	pool := s.deps.Store.Pool
	selected, err := selectThreads(ctx, pool, page.started, statement, args...)
	if err != nil {
		return askThreadPage{}, err
	}
	result := askThreadPage{Threads: make([]askThreadRow, 0, len(selected.positions)), Before: selected.before, Remaining: selected.remaining}
	if len(selected.positions) == 0 {
		return result, nil
	}
	asks, lastReplies, err := queryAskReads(ctx, pool, who, askThreadRowsQuery, selected.ids())
	if err != nil {
		return askThreadPage{}, err
	}
	var summaries map[string]threadRowSummary
	var replies map[string][]model.Comment
	if page.rows {
		if summaries, replies, err = s.askThreadRows(ctx, who, asks, withThread); err != nil {
			return askThreadPage{}, err
		}
	}
	reads, err := s.shapeIssueAskRows(ctx, who, asks, lastReplies, withThread, trees, replies)
	if err != nil {
		return askThreadPage{}, err
	}
	for i, read := range reads {
		result.Threads = append(result.Threads, askThreadRow{issueAskRow: read, threadRowSummary: summaries[read.ID], LastActivityAt: selected.positions[i].activity()})
	}
	return result, nil
}

// askThreadRows is each ask's row summary under replies=row, from the ask, its answer, its
// resolution and one light walk of its comments (askThreadEntriesQuery), and where withThread
// the newest replies of each ask's thread, read whole for who, which its thread holds in place
// of every reply; nil without withThread.
func (s *server) askThreadRows(ctx context.Context, who model.Actor, asks []model.Ask, withThread bool) (map[string]threadRowSummary, map[string][]model.Comment, error) {
	pool := s.deps.Store.Pool
	askIDs := make([]string, len(asks))
	entries := make([]threadEntry, 0, len(asks))
	for index, ask := range asks {
		askIDs[index] = ask.ID
		entries = append(entries, threadEntry{thread: ask.ID, author: ask.Author, at: ask.CreatedAt})
		if ask.Answer != nil {
			entries = append(entries, threadEntry{thread: ask.ID, author: model.Actor{Kind: "user", ID: ask.Answer.User}, at: ask.Answer.At})
		}
		if ask.Resolution != nil {
			entries = append(entries, threadEntry{thread: ask.ID, author: ask.Resolution.Actor, at: ask.Resolution.At})
		}
	}
	comments, err := scanThreadEntries(ctx, pool, askThreadEntriesQuery, askIDs)
	if err != nil {
		return nil, nil, err
	}
	summaries, picked := summarizeThreadRows(append(entries, comments...))
	if !withThread {
		return summaries, nil, nil
	}
	threadsOf := make(map[string][]string)
	for thread, ids := range picked {
		for _, id := range ids {
			threadsOf[id] = append(threadsOf[id], thread)
		}
	}
	rows, err := pool.Query(ctx, `select `+commentColumns+` from comments where id = any($1::uuid[]) order by created_at, id`, pickedReplies(picked))
	if err != nil {
		return nil, nil, err
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanComment(row) })
	if err != nil {
		return nil, nil, err
	}
	if read, err = s.hydrateCommentSideTables(ctx, pool, who, read); err != nil {
		return nil, nil, err
	}
	replies := make(map[string][]model.Comment, len(asks))
	for _, id := range askIDs {
		replies[id] = []model.Comment{}
	}
	for _, comment := range read {
		for _, thread := range threadsOf[comment.ID] {
			replies[thread] = append(replies[thread], comment)
		}
	}
	return summaries, replies, nil
}

// shapeIssueAskRows builds the rows shared by listIssueAsks and readAskThreadPage. One tree
// reader serves the asks and any requested threads so their texts can be resolved together.
// replies, where it is not nil, is the replies each thread holds (askThreadRows, under
// replies=row); nil reads every reply of each thread.
func (s *server) shapeIssueAskRows(ctx context.Context, who model.Actor, asks []model.Ask, lastReplies map[string]model.AskLastReply, withThread, trees bool, replies map[string][]model.Comment) ([]issueAskRow, error) {
	reader := s.readDisplayTrees(ctx, trees)
	rows := make([]issueAskRow, len(asks))
	for i, ask := range asks {
		rows[i].shapedAsk.Ask = ask
		rows[i].shapedAsk.shape(reader)
		if reply, ok := lastReplies[ask.ID]; ok {
			rows[i].LastReply = &reply
		}
	}
	if withThread {
		if err := s.attachIssueAskThreads(ctx, who, rows, reader, replies); err != nil {
			return nil, err
		}
	}
	reader.resolve()
	return rows, nil
}
