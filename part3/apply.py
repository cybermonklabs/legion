"""usage: python3 -I apply.py <worktree>, on a tree that has part 2: adds ask=none, among= and sort by last_activity_at to the list of comments, and last_activity_at to a row. Each line is checked."""
import sys,os
E=sys.argv[1]+'/packages/envoy/'; H=os.path.dirname(os.path.abspath(__file__))+'/'
def edit(path,*changes):
    s=open(E+path).read()
    for a,b in changes:
        assert s.count(a)==1,(path,s.count(a),a[:90]); s=s.replace(a,b)
    open(E+path,'w').write(s)
A='internal/dispatch/api/'; C=A+'conversations/'
edit('internal/dispatch/platform/resource/paging.go',
('''func PagedBy(order keyset.Order) Paging {
	err := order.Check()
	if err == nil && !order.Fixed {
		err = fmt.Errorf("the order %s is not fixed", order.Name)
	}
	if err != nil {
		panic(fmt.Sprintf("a list has no next page: %v", err))
	}
	return Paging{order: order}
}
''','''func PagedBy(order keyset.Order) Paging {
	if !order.Fixed {
		panic(fmt.Sprintf("a list has no next page: the order %s is not fixed", order.Name))
	}
	return PagedByMoving(order)
}

// PagedByMoving is the paging of a list in an order that is not fixed. A row that moves towards the first page before the reader
// came to it is on none of the later pages, so a list offers such an order only beside a fixed one, and its description says so.
func PagedByMoving(order keyset.Order) Paging {
	if err := order.Check(); err != nil {
		panic(fmt.Sprintf("a list has no next page: %v", err))
	}
	return Paging{order: order}
}
'''))
edit(A+'core/conversationkit/thread_pages.go',
('''   and ($10 = '' or ($10 = 'in') = coalesce(bool_or(author->>'kind' = 'user' or
    (reply_to is null and anchor is not null) or replies_to_quote is not null or
    (select true from item_person_mentions named where named.comment_id = comments.id limit 1) is not null or
    (reply_to is null and (select true from user_threads inbox where inbox.thread_id = comments.id and inbox.kind in ('comment', 'message') limit 1) is not null) or
    (reply_to is null and (note or moved and author->>'kind' = 'session' and not exists (
     select from comment_mentions where comment_id = comments.id and added_at is null offset 0)))), false))
   and ($10 = '' or not bool_or(reply_to is null and anchor is null and author->>'kind' = 'session' and author->>'id' = $11))
 )`
''','''   and ` + ThreadInView("$10", "$11") + `
 )`

// ThreadInView is the condition of a group of rows of comments, those of one thread, that keeps the thread in the view that the
// parameter view names: in has the threads of people, none has every other, and an empty one has each thread. daemon is the
// parameter of the session id of the issue's Legion daemon, whose own threads are in neither view.
func ThreadInView(view, daemon string) string {
	return `(` + view + ` = '' or (` + view + ` = 'in') = coalesce(bool_or(author->>'kind' = 'user' or
    (reply_to is null and anchor is not null) or replies_to_quote is not null or
    (select true from item_person_mentions named where named.comment_id = comments.id limit 1) is not null or
    (reply_to is null and (select true from user_threads inbox where inbox.thread_id = comments.id and inbox.kind in ('comment', 'message') limit 1) is not null) or
    (reply_to is null and (note or moved and author->>'kind' = 'session' and not exists (
     select from comment_mentions where comment_id = comments.id and added_at is null offset 0)))), false))
   and (` + view + ` = '' or not bool_or(reply_to is null and anchor is null and author->>'kind' = 'session' and author->>'id' = ` + daemon + `))`
}
'''))
edit('dispatchops/comments/list.go',
('''// Paging is the paging of the list in the order that the query names.
func (in *ListInput) Paging() resource.Paging {
	if in.Sort == "-created_at" {
		return newestFirst
	}
	return oldestFirst
}
''','''// active is the order of the threads by their last comment, which each new comment changes. The statement that reads a page names
// the time of that comment activity.at.
var active = keyset.Order{Name: "last_activity_at", Columns: []keyset.Column{
	{SQL: "activity.at", Type: keyset.Time}, {SQL: "listed.id", Type: keyset.UUID},
}}

var leastActiveFirst, mostActiveFirst = resource.PagedByMoving(active), resource.PagedByMoving(active.Reversed())

// Paging is the paging of the list in the order that the query names.
func (in *ListInput) Paging() resource.Paging {
	switch in.Sort {
	case "-created_at":
		return newestFirst
	case "last_activity_at":
		return leastActiveFirst
	case "-last_activity_at":
		return mostActiveFirst
	}
	return oldestFirst
}

// ByActivity is whether the query names the order that each new comment changes.
func (in *ListInput) ByActivity() bool { return strings.HasSuffix(in.Sort, active.Name) }
'''),
('		Orders:       oldestFirst.Orders(),\n','		Orders:       slices.Concat(oldestFirst.Orders(), leastActiveFirst.Orders()),\n'),
('''and include=replies gives each row the whole thread below it. " +
''','''and include=replies gives each row the whole thread below it. " +
			"In the order of last_activity_at a thread moves when somebody writes in it, so one that moves past the reader between two pages is on none of the later pages: read again from the first page to have each thread. " +
'''),
('''	Include   []string `query:"include"''','''	Ask       string   `query:"ask" enum:"none" doc:"none leaves out the comments under the questions of the issue. It stands beside issue alone."`
	Among     string   `query:"among" enum:"people,agents" doc:"One of two views of an issue's threads, beside issue and reply_to=none. people has each thread in which a person wrote or is named, and each on a text. agents has every other. A thread that the Legion daemon of the project began with no text under it is in neither."`
	Include   []string `query:"include"'''),
('''enum:"created_at,-created_at" default:"created_at" doc:"The order of the rows: the oldest first, or with -created_at the newest. The replies of a row stand oldest first in both."`''',
 '''enum:"created_at,-created_at,last_activity_at,-last_activity_at" default:"created_at" doc:"The order of the rows: the oldest first, or with -created_at the newest. -last_activity_at has the thread with the newest comment first, and needs reply_to=none. The replies of a row stand oldest first in each order."`'''),
('''	Replies []displaymodel.CommentItem `json''','''	LastActivityAt time.Time                  `json:"last_activity_at,omitzero" doc:"When the last comment of the thread was written. Left out unless the query has reply_to=none."`
	Replies        []displaymodel.CommentItem `json'''),
('	"slices"\n','	"slices"\n	"strings"\n	"time"\n'))
edit(C+'comment_list.go',
('''	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.id
	}
''','''	ids, active := make([]string, len(rows)), make(map[string]time.Time, len(rows))
	for index, row := range rows {
		ids[index], active[row.id] = row.id, row.active
	}
'''),
('comments.CommentRow{CommentItem: post.CommentItem, Replies: post.Replies}','comments.CommentRow{CommentItem: post.CommentItem, LastActivityAt: active[post.ID], Replies: post.Replies}'),
('	"slices"\n','	"slices"\n	"time"\n'))
edit(C+'comment_list_ids.go',
('''// commentListing is which comments a list has: a condition on the rows that its statements name listed.
type commentListing struct {
	with, where string
	arguments   []any
}

const firstOfAThread = " and listed.reply_to is null"

func commentsOfIssue(issue string, firstAlone bool) commentListing {
	return commentListing{where: "listed.issue_key = $1", arguments: []any{issue}}.keeping(firstAlone)
}
''','''// commentListing is which comments a list has: a condition on the rows that its statements name listed. Where threads is set, these
// are first comments of threads, and replies is the condition of the rows named reply that the reader may know of.
type commentListing struct {
	with, where, replies string
	threads              bool
	arguments            []any
}

func commentsOfIssue(in *comments.ListInput) commentListing {
	listing := commentListing{where: "listed.issue_key = $1", arguments: []any{in.Issue}}
	if in.Ask == "none" {
		listing.where += " and listed.ask_id is null"
	}
	if in.Among != "" {
		listing.where += ` and listed.id in (select coalesce(reply_to, id) from comments where issue_key = $1
			group by coalesce(reply_to, id) having ` + conversationkit.ThreadInView("$2", "$3") + `)`
		listing.arguments = append(listing.arguments, map[string]string{"people": "in", "agents": "none"}[in.Among], core.LegionDaemonSessionOf(in.Issue))
	}
	return listing.keeping(in.ReplyTo == "none")
}
'''),
('''		return commentListing{where: "listed.issue_key = $1 and listed.anchor->>'artifact_id' = $2" + firstOfAThread, arguments: []any{issue, document}}
''','''		return commentListing{where: "listed.issue_key = $1 and listed.anchor->>'artifact_id' = $2", arguments: []any{issue, document}}.keeping(true)
'''),
('''	person, session := refs.DirectPostReader(who)
	return commentListing{
		where:     `listed.id = any($1::uuid[]) and (` + access.EveryRowSeen("$2") + ` or ` + access.PostClause("listed", "$2") + `) and ` + refs.DirectPostPartySQL("listed", "$3", "$4"),
''','''	person, session := refs.DirectPostReader(who)
	readable := func(post string) string {
		return `(` + access.EveryRowSeen("$2") + ` or ` + access.PostClause(post, "$2") + `) and ` + refs.DirectPostPartySQL(post, "$3", "$4")
	}
	return commentListing{
		where: `listed.id = any($1::uuid[]) and ` + readable("listed"), replies: ` and ` + readable("reply"),
'''),
('''	if firstAlone {
		listing.where += firstOfAThread
	}
	return listing
''','''	if firstAlone {
		listing.threads, listing.where = true, listing.where+" and listed.reply_to is null"
	}
	return listing
'''),
('''type listedComment struct {
	id    string
	place keyset.Place
}
''','''// listedComment is one row of a page. active is zero where the list is not of threads.
type listedComment struct {
	id     string
	place  keyset.Place
	active time.Time
}
'''),
('''	from := ` from comments listed where ` + listing.where
''','''	from, where, active := ` from comments listed`, ` where `+listing.where, `null::timestamptz`
'''),
('`select count(*)`+from, listing','`select count(*)`+from+where, listing'),
('''	if page.Limit > 0 {
''','''	if page.Limit > 0 {
		if listing.threads {
			from += ` cross join lateral (select greatest(listed.created_at, max(reply.created_at)) as at
				from comments reply where reply.reply_to = listed.id` + listing.replies + `) activity`
			active = `activity.at`
		}
'''),
("`select listed.id::text, `+page.Order.Place()+from+` and `+behind+","`select listed.id::text, `+active+`, `+page.Order.Place()+from+where+` and `+behind+"),
('''				var place []*string
				if err := rows.Scan(&row.id, &place); err != nil {
					return err
				}
''','''				var at *time.Time
				var place []*string
				if err := rows.Scan(&row.id, &at, &place); err != nil {
					return err
				}
				if at != nil {
					row.active = *at
				}
'''),
('	"slices"\n','	"slices"\n	"time"\n'),
('	"github.com/sjawhar/envoy/internal/dispatch/access"\n','	"github.com/sjawhar/envoy/dispatchops/comments"\n	"github.com/sjawhar/envoy/internal/dispatch/access"\n'),
('	"github.com/sjawhar/envoy/internal/dispatch/api/core"\n','	"github.com/sjawhar/envoy/internal/dispatch/api/core"\n	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"\n'))
edit(C+'comment_list_owners.go',
('''	case slices.Contains(in.Include, "replies") && in.ReplyTo == "" && owner != "ids":
		return apicode.RefuseInput("include", apicode.InvalidInput, "include=replies needs reply_to=none or ids: this list has each reply as a row of its own")
	}
	return apiform.RefuseFormAtCut(ctx, owner == "ids", "ids", "comments are read by their ids at the present only")
''','''	case slices.Contains(in.Include, "replies") && in.ReplyTo == "" && owner != "ids":
		return apicode.RefuseInput("include", apicode.InvalidInput, "include=replies needs reply_to=none or ids: this list has each reply as a row of its own")
	case in.ByActivity() && in.ReplyTo == "":
		return apicode.RefuseInput("sort", apicode.InvalidInput, "sort by last_activity_at needs reply_to=none: it is the order of whole threads")
	case in.Among != "" && (in.ReplyTo == "" || owner != "issue"):
		return apicode.RefuseInput("among", apicode.InvalidInput, "among needs issue and reply_to=none: it is a view of an issue's threads")
	case in.Ask != "" && owner != "issue":
		return apicode.RefuseInput("ask", apicode.InvalidInput, "ask=none needs issue: it leaves out what stands under the questions of an issue")
	}
	return cmp.Or(
		apiform.RefuseFormAtCut(ctx, owner == "ids", "ids", "comments are read by their ids at the present only"),
		apiform.RefuseFormAtCut(ctx, in.ByActivity(), "sort", "the order of last_activity_at is read at the present only"),
		apiform.RefuseFormAtCut(ctx, in.Among != "", "among", "the views of an issue's threads are read at the present only"),
	)
'''),
('	return commentsOfIssue(in.Issue, firstAlone), nil\n','	return commentsOfIssue(in), nil\n'),
('import (\n','import (\n	"cmp"\n'))
T=A+'tests/conversations/'
open(E+T+'comment_list_views_test.go','w').write(open(H+'comment_list_views_test.go').read())
edit(T+'comment_list_threads_test.go',
('''		delete(item, "replies")
		thread := []map[string]any{item}
		for _, reply := range replies {
			thread = append(thread, reply.(map[string]any))
		}
''','''		last := item["last_activity_at"]
		delete(item, "replies")
		delete(item, "last_activity_at")
		thread := []map[string]any{item}
		for _, reply := range replies {
			thread = append(thread, reply.(map[string]any))
		}
		if written := thread[len(thread)-1]["created_at"]; how != "by ids with the replies" && last != written {
			t.Errorf("%s: the last activity of %q is %v, want %v, when its last comment was written", how, f.names[fmt.Sprint(item["id"])], last, written)
		}
'''),
('''				delete(row, "replies")
				hold(row)
''','''				if last := row["last_activity_at"]; len(replies) > 0 && last != replies[len(replies)-1].(map[string]any)["created_at"] {
					t.Errorf("%s: GET %s gives the last activity %v of %v, want when its last reply was written", how, address, last, row["id"])
				}
				delete(row, "replies")
				delete(row, "last_activity_at")
				hold(row)
'''))
edit(T+'comment_list_test.go',
('''	"ids at a past time":              {http.StatusBadRequest, "AS_OF_NOT_SERVED", "ids"},
''','''	"ids at a past time":              {http.StatusBadRequest, "AS_OF_NOT_SERVED", "ids"},
	"the activity of each comment":    {http.StatusBadRequest, "INVALID_INPUT", "sort"},
	"the activity at a past time":     {http.StatusBadRequest, "AS_OF_NOT_SERVED", "sort"},
	"a view of each comment":          {http.StatusBadRequest, "INVALID_INPUT", "among"},
	"a view at a past time":           {http.StatusBadRequest, "AS_OF_NOT_SERVED", "among"},
	"a document without questions":    {http.StatusBadRequest, "INVALID_INPUT", "ask"},
'''),
('''		"ids at a past time":              "ids=" + f.ids["on the text"] + "&as_of=" + url.QueryEscape(f.rig.Cut(t).String()),
''','''		"ids at a past time":              "ids=" + f.ids["on the text"] + "&as_of=" + url.QueryEscape(f.rig.Cut(t).String()),
		"the activity of each comment":    "issue=" + f.issue + "&sort=-last_activity_at",
		"the activity at a past time":     "issue=" + f.issue + "&reply_to=none&sort=-last_activity_at&as_of=" + url.QueryEscape(f.rig.Cut(t).String()),
		"a view of each comment":          "issue=" + f.issue + "&among=people",
		"a view at a past time":           "issue=" + f.issue + "&reply_to=none&among=agents&as_of=" + url.QueryEscape(f.rig.Cut(t).String()),
		"a document without questions":    "artifact=" + f.document + "&ask=none",
'''))
edit(A+'tests/rest/paged_comments_test.go',
('		apitest.SeedExec(t, database, "a comment leaves", `delete from comments where id = $1`, comment)\n','		apitest.SeedExec(t, database, "a comment leaves", `delete from comments where id = $1 or reply_to = $1`, comment)\n'),
('''	send := func(target string)''','''	answer := func(comment string, minute int) {
		t.Helper()
		apitest.SeedExec(t, database, "a thread without replies", `delete from comments where reply_to = $1`, comment)
		if minute > 0 {
			apitest.SeedExec(t, database, "a reply", `insert into comments (issue_key, author, body, reply_to, created_at)
				values ('PAGE-1', '{"kind": "user", "id": "bob"}', 'A reply', $1, $2)`, comment, start.Add(time.Duration(minute)*time.Minute))
		}
	}
	send := func(target string)'''),
('"/api/v2/comments?issue=PAGE-1"','"/api/v2/comments?issue=PAGE-1&reply_to=none"'),
('''				put(number, minute)
''','''				put(number, minute)
				answer(id(number), 20+minute)
'''),
('''				put(last, 9)
''','''				put(last, 90)
'''),
('''		change: map[string]func(string, bool){
''','''		change: map[string]func(string, bool){
			"last reply": func(comment string, toStart bool) {
				answer(comment, map[bool]int{false: 80}[toStart])
			},
'''))
print('part 3 edited')
