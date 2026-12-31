//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/issuelistseed"
)

const (
	walkLabel       = "walk-label"
	walkPriority    = "1"
	walkWord        = "walkword"
	walkLiveSession = "ses_continuation_live"
	walkHidden      = "HIDDEN"
)

type continuedWalks struct {
	database *store.Store
	handler  http.Handler
	project  string
	reader   string
	writer   string
	anchor   string
	advances string
	orphan   string
	keys     []string
	creates  int
	asReader pageSender
	readOnly pageSender
}

type continuedWalkRow struct {
	name    string
	filters url.Values
	limit   int
	send    pageSender
}

func newContinuedWalks(t *testing.T) *continuedWalks {
	t.Helper()
	roster := &apitest.FakeRoster{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: clocktest.Held()})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(rig.Served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(rig.Served))) = 0, 0
	corpus, err := issuelistseed.Seed(t.Context(), rig.Database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	roster.Set(walkLiveSession, continuationLiveRole)
	w := &continuedWalks{
		database: rig.Database, handler: rig.Handler, project: corpus.LargestProject,
		reader: issuelistseed.Login(1), writer: issuelistseed.Login(0),
	}
	for _, priority := range corpus.Priorities {
		if priority.Issues == 0 {
			w.advances = priority.ID
		}
	}
	if w.advances == "" {
		t.Fatalf("Scale(120) names no priority that no issue advances: %+v", corpus.Priorities)
	}

	stored := apitest.LoadStoredIssues(t, w.database)
	w.keys = slices.Sorted(maps.Keys(stored))
	children := map[string]int{}
	for _, issue := range stored {
		if issue.Parent != nil {
			children[*issue.Parent]++
		}
	}
	var open, closed, leaves []string
	every := map[int][]string{}
	for index, key := range w.keys {
		if stored[key].ClosedAt == nil {
			open = append(open, key)
		} else {
			closed = append(closed, key)
		}
		if children[key] == 0 {
			leaves = append(leaves, key)
		}
		for _, step := range []int{2, 3, 4, 5} {
			if index%step == 0 {
				every[step] = append(every[step], key)
			}
		}
	}
	if len(open) < 30 || len(closed) < 10 || len(leaves) < 74 || len(w.keys) < 99 {
		t.Fatalf("Scale(120) holds %d open issues, %d closed, %d leaves and %d issues, want at least 30, 10, 74 and 99", len(open), len(closed), len(leaves), len(w.keys))
	}
	routed, pins := open[:20], slices.Concat(open[20:30], closed[:10])
	stating, inheriting := leaves[41:57], leaves[57:73]
	w.anchor, w.orphan = leaves[0], leaves[73]
	seed := func(what, statement string, arguments ...any) {
		apitest.SeedExec(t, w.database, what, statement, arguments...)
	}
	seed("route twenty open issues to the live role", `update issues set route = $2 where key = any($1::text[])`, routed, "role:"+continuationLiveRole)
	seed("give the routed issues two statuses", `
		update issues set status = case when key = any($1::text[]) then 'backlog' else 'todo' end
		where key = any($2::text[])`, routed[:10], routed)
	seed("pin twenty issues for the reader", `
		insert into user_issue_state (login, issue_key, pinned)
		select $2, k, true from unnest($1::text[]) as k
		on conflict (login, issue_key) do update set pinned = true`, pins, w.reader)
	seed("read every third issue as the reader", `
		insert into user_issue_state (login, issue_key, last_read_seq)
		select $2, i.key, i.last_seq from issues i where i.key = any($1::text[])
		on conflict (login, issue_key) do update set last_read_seq = excluded.last_read_seq`, every[3], w.reader)
	seed("hang forty leaves under the anchor", `update issues set parent_key = $2 where key = any($1::text[])`, leaves[1:41], w.anchor)
	seed("label every fifth issue and the routed ones", `update issues set labels = array[$2::text] where key = any($1::text[])`, slices.Concat(every[5], routed), walkLabel)
	seed("give every fourth issue priority 1 and a word of its title", `
		update issues set priority = $2::smallint, title = title || ' ' || $3 where key = any($1::text[])`, every[4], walkPriority, walkWord)
	seed("state the priority on sixteen leaves", `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select $2, k, $3, $4, $5, now(), jsonb_build_object('kind', 'user', 'id', $6::text), $7, true
		from unnest($1::text[]) as k`,
		stating, prioritystore.KindIssue, prioritystore.RelationAdvances, prioritystore.KindPriority, w.advances, w.writer, prioritystore.NoEvent)
	seed("reopen the stating leaves", `update issues set status = 'todo', closed_at = null where key = any($1::text[])`, stating)
	seed("hang a leaf under each stating leaf", `
		update issues i set parent_key = p.parent
		from unnest($1::text[], $2::text[]) as p(key, parent)
		where i.key = p.key`, inheriting, stating)
	seed("ask an open question on every second issue", `
		insert into asks (issue_key, author, question, state)
		select k, jsonb_build_object('kind', 'session', 'id', $2::text), 'Which way?', 'open' from unnest($1::text[]) as k`, every[2], walkLiveSession)
	seed("clear the claims of the seed", `update issues set claimed_by = null, claimed_at = null`)
	seed("claim every third issue by the live session, and every fifth of the rest by one that is gone", `
		update issues i set claimed_by = jsonb_build_object('kind', 'session', 'id', c.session), claimed_at = now()
		from (select key, case when key = any($1::text[]) then $3::text when key = any($2::text[]) then 'ses_continuation_gone' end as session from issues) c
		where c.key = i.key and c.session is not null`, every[3], every[5], walkLiveSession)
	seed("write the private project", `
		insert into projects (key, name, default_assignee, next_number, visibility) values ($1, 'A private project', $2, 2, 'private')`, walkHidden, w.writer)
	seed("write the private parent", `
		insert into issues (key, project_key, number, title, status, rank, created_by)
		values ($1 || '-1', $1, 1, 'A parent the reader may not read', 'todo', 'm', jsonb_build_object('kind', 'user', 'id', $2::text))`, walkHidden, w.writer)
	seed("hang a leaf under the private parent", `update issues set parent_key = $2 where key = $1`, w.orphan, walkHidden+"-1")

	caller := testserver.NewBrokerCaller(t)
	const token = "a-read-only-token-walking-a-continued-list"
	rig.Broker.Says(token, apitest.ReadOnlyToken(caller.Jkt))
	w.asReader, w.readOnly = signedInAs(rig.Handler, w.reader), presentingBrokerToken(rig, caller, token)
	return w
}

func (w *continuedWalks) routes() []continuedWalkRow {
	return []continuedWalkRow{
		{name: "/api/v2/issues", filters: url.Values{"project": {w.project}}},
		{name: "/api/v2/projects/" + w.project + "/issues", filters: url.Values{}},
	}
}

type walkWrites struct {
	filters                                        url.Values
	send                                           pageSender
	listTarget, wantCreated                        string
	kept                                           []string
	statusMoved, rankMoved, created, closed, aside string
}

var walkAsideFilters = []string{"route_status", "pinned", "open_asks", "unread", "claim", "roots"}

func (wrote *walkWrites) asides() bool {
	return slices.ContainsFunc(walkAsideFilters, wrote.filters.Has)
}

func (wrote *walkWrites) byRank() bool { return wrote.filters.Get("sort") == "rank" }

func (wrote *walkWrites) done() bool {
	return wrote.statusMoved != "" && wrote.rankMoved != "" && wrote.created != "" && wrote.closed != "" && (wrote.aside != "" || !wrote.asides())
}

func (wrote *walkWrites) taken(key string) bool {
	return slices.Contains([]string{wrote.statusMoved, wrote.rankMoved, wrote.closed, wrote.aside}, key)
}

func (wrote *walkWrites) standing(t *testing.T) []string {
	t.Helper()
	today := wrote.send(t, targetWith(t, wrote.listTarget, "limit", "250"))
	if today.Code != http.StatusOK {
		t.Fatalf("the list as it stands: status=%d body=%s", today.Code, today.Body.String())
	}
	return pageKeys(apitest.DecodeV2IssueListPage(t, today))
}

func (w *continuedWalks) crossing(t *testing.T, wrote *walkWrites, readCount int, change func(*apitest.StoredIssueMeta) bool) string {
	t.Helper()
	compare := oracleCompareIssues
	if wrote.byRank() {
		compare = oracleCompareRank
	}
	issues, today := apitest.LoadStoredIssues(t, w.database), wrote.standing(t)
	for _, key := range slices.Backward(wrote.kept[min(readCount, len(wrote.kept)):]) {
		if wrote.taken(key) || !slices.Contains(today, key) {
			continue
		}
		metas := make([]apitest.StoredIssueMeta, 0, len(today))
		changed := false
		for _, k := range today {
			meta := issues[k]
			if k == key {
				changed = change(&meta)
			}
			metas = append(metas, meta)
		}
		slices.SortFunc(metas, compare)
		if changed && slices.IndexFunc(metas, func(meta apitest.StoredIssueMeta) bool { return meta.Key == key }) < readCount {
			return key
		}
	}
	return ""
}

func (w *continuedWalks) requireStandsRead(t *testing.T, wrote *walkWrites, key string, readCount int) {
	t.Helper()
	if place := slices.Index(wrote.standing(t), key); place < 0 || place >= readCount {
		t.Errorf("%s stands at place %d of the list as it stands, want one of the %d places already read", key, place, readCount)
	}
}

func (w *continuedWalks) write(t *testing.T, wrote *walkWrites, readCount int) {
	t.Helper()
	unread := wrote.kept[min(readCount, len(wrote.kept)):]
	issues := apitest.LoadStoredIssues(t, w.database)
	if wrote.statusMoved == "" {
		first := issues[wrote.kept[0]].Status
		key := ""
		if wrote.byRank() {
			for _, candidate := range slices.Backward(unread) {
				if !wrote.taken(candidate) && issues[candidate].Status != first {
					key = candidate
					break
				}
			}
		} else {
			key = w.crossing(t, wrote, readCount, func(m *apitest.StoredIssueMeta) bool {
				changed := m.Status != first
				m.Status = first
				return changed
			})
		}
		if key != "" {
			apitest.SeedExec(t, w.database, "change an unread issue's status", `
				update issues set status = $2, closed_at = case when $2 = 'done' then coalesce(closed_at, now()) end
				where key = $1`, key, first)
			wrote.statusMoved = key
			if !wrote.byRank() {
				w.requireStandsRead(t, wrote, key, readCount)
			}
		}
	}
	if wrote.rankMoved == "" {
		if key := w.crossing(t, wrote, readCount, func(m *apitest.StoredIssueMeta) bool {
			changed := m.Rank != "!"
			m.Rank = "!"
			return changed
		}); key != "" {
			apitest.SeedExec(t, w.database, "move an unread issue's rank first", `update issues set rank = '!' where key = $1`, key)
			wrote.rankMoved = key
			w.requireStandsRead(t, wrote, key, readCount)
		}
	}
	if wrote.created == "" {
		wrote.created = w.create(t, wrote)
	}
	if wrote.closed == "" {
		for _, key := range slices.Backward(unread) {
			if !wrote.taken(key) && issues[key].ClosedAt == nil {
				apitest.SeedExec(t, w.database, "close an unread issue", `update issues set status = 'done', closed_at = now() where key = $1`, key)
				wrote.closed = key
				break
			}
		}
	}
	if wrote.asides() && wrote.aside == "" {
		for _, key := range slices.Backward(unread) {
			if !wrote.taken(key) {
				w.setAside(t, wrote, key)
				wrote.aside = key
				break
			}
		}
	}
}

func (w *continuedWalks) create(t *testing.T, wrote *walkWrites) string {
	t.Helper()
	w.creates++
	create := map[string]any{"project": w.project, "force": true,
		"title": fmt.Sprintf("Created by writer number %d while a reader pages the %s", w.creates, walkWord)}
	if wrote.filters.Has("ancestor") || wrote.filters.Has("parent") {
		create["parent"] = w.anchor
	}
	if wrote.filters.Has("label") {
		create["labels"] = []string{walkLabel}
	}
	if wrote.filters.Has("priority") {
		create["priority"] = json.RawMessage(walkPriority)
	}
	if wrote.filters.Has("advances") {
		create["advances"] = []string{w.advances}
	}
	created := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues", create, w.writer)
	if created.Code != http.StatusCreated {
		t.Fatalf("the writer's create: status=%d body=%s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	if wrote.wantCreated != "" && key != wrote.wantCreated {
		t.Fatalf("the writer's create answered %s, want %s, which the walk's key= names", key, wrote.wantCreated)
	}
	switch {
	case wrote.filters.Has("route_status"):
		apitest.SeedExec(t, w.database, "route the created issue to the live role", `update issues set route = $2 where key = $1`, key, "role:"+continuationLiveRole)
	case wrote.filters.Has("pinned"):
		apitest.SeedExec(t, w.database, "pin the created issue", `
			insert into user_issue_state (login, issue_key, pinned) values ($2, $1, true)
			on conflict (login, issue_key) do update set pinned = true`, key, w.reader)
	case wrote.filters.Has("status"):
		apitest.SeedExec(t, w.database, "give the created issue a status of the filter", `update issues set status = $2 where key = $1`, key, wrote.filters["status"][0])
	case wrote.filters.Has("open_asks"):
		apitest.SeedExec(t, w.database, "ask on the created issue", `
			insert into asks (issue_key, author, question, state) values ($1, jsonb_build_object('kind', 'session', 'id', $2::text), 'Which way?', 'open')`, key, walkLiveSession)
	}
	if !slices.Contains(wrote.standing(t), key) {
		t.Fatalf("the list as it stands leaves out %s, which the writer created to match the walk's filter", key)
	}
	return key
}

func (w *continuedWalks) setAside(t *testing.T, wrote *walkWrites, key string) {
	t.Helper()
	switch {
	case wrote.filters.Has("route_status"):
		apitest.SeedExec(t, w.database, "let an unread issue's route lapse", `update issues set route = $2 where key = $1`, key, "role:"+continuationDeadRole)
	case wrote.filters.Has("pinned"):
		apitest.SeedExec(t, w.database, "unpin an unread issue", `update user_issue_state set pinned = false where issue_key = $1 and login = $2`, key, w.reader)
	case wrote.filters.Has("open_asks"):
		apitest.SeedExec(t, w.database, "delete an unread issue's ask", `delete from asks where issue_key = $1`, key)
	case wrote.filters.Has("unread"):
		apitest.SeedExec(t, w.database, "read an unread issue", `
			insert into user_issue_state (login, issue_key, last_read_seq) select $2, key, last_seq from issues where key = $1
			on conflict (login, issue_key) do update set last_read_seq = excluded.last_read_seq`, key, w.reader)
	case wrote.filters.Has("claim"):
		apitest.SeedExec(t, w.database, "claim an unread issue", `
			update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`, key, walkLiveSession)
	case wrote.filters.Has("roots"):
		apitest.SeedExec(t, w.database, "hang an unread root under the created issue", `update issues set parent_key = $2 where key = $1`, key, wrote.created)
	}
	if slices.Contains(wrote.standing(t), key) {
		t.Errorf("the list as it stands still holds %s, which the writer took out of the filter", key)
	}
}

func (w *continuedWalks) walk(t *testing.T, row, on continuedWalkRow) continuedWalk {
	t.Helper()
	query := url.Values{}
	for _, values := range []url.Values{on.filters, row.filters} {
		for key, value := range values {
			query[key] = slices.Clone(value)
		}
	}
	wrote := &walkWrites{filters: query, send: row.send}
	if query.Has("key") {
		var next int
		if err := w.database.Pool.QueryRow(t.Context(), `select next_number from projects where key = $1`, w.project).Scan(&next); err != nil {
			t.Fatalf("read %s's next_number: %v", w.project, err)
		}
		wrote.wantCreated = fmt.Sprintf("%s-%d", w.project, next)
		query["key"] = append(query["key"], wrote.wantCreated)
	}
	wrote.listTarget = on.name + "?" + query.Encode()
	whole := row.send(t, targetWith(t, wrote.listTarget, "limit", "250"))
	if whole.Code != http.StatusOK {
		t.Fatalf("the whole list: status=%d body=%s", whole.Code, whole.Body.String())
	}
	wholePage := apitest.DecodeV2IssueListPage(t, whole)
	wrote.kept = pageKeys(wholePage)
	if wholePage.Total == nil || *wholePage.Total != len(wrote.kept) {
		t.Fatalf("the whole list answers %d issues of total %v: it does not fit one request of 250", len(wrote.kept), wholePage.Total)
	}
	if len(wrote.kept) <= 3*row.limit {
		t.Fatalf("the list holds %d issues, no more than three pages of %d", len(wrote.kept), row.limit)
	}
	first := targetWith(t, targetWith(t, wrote.listTarget, "limit", strconv.Itoa(row.limit)), "continuation", "true")
	walk := walkContinuedList(t, row.send, first, func(read []string) {
		if !wrote.done() {
			w.write(t, wrote, len(read))
		}
	})
	if !wrote.done() {
		t.Fatalf("by the last of the walk's %d pages the writer had moved %q's status and %q's rank, created %q, closed %q and set %q aside, and no unread issue allowed the rest",
			len(walk.responses), wrote.statusMoved, wrote.rankMoved, wrote.created, wrote.closed, wrote.aside)
	}
	got := walk.keys()
	if !slices.Equal(got, wrote.kept) {
		t.Errorf("the walk's %d pages answer\n%v\nwant each key of the list recorded before its first page once, in its order\n%v", len(walk.responses), got, wrote.kept)
	}
	if len(walk.responses) <= 3 {
		t.Errorf("the walk read %d pages, want more than three", len(walk.responses))
	}
	if slices.Contains(got, wrote.created) {
		t.Errorf("the walk answers %s, which the writer created after its first page", wrote.created)
	}
	if place := slices.Index(got, wrote.closed); place < 0 || walk.items[place].Status != "done" {
		t.Errorf("the closed issue %s stands at place %d of the walk, want it at its place showing done", wrote.closed, place)
	}
	if query.Has("route_status") {
		place := slices.Index(got, wrote.aside)
		if place < 0 || walk.items[place].RouteStatus == nil || *walk.items[place].RouteStatus != model.RouteNoHolder {
			t.Errorf("the issue whose route lapsed, %s, stands at place %d of the walk, want it at its place with route_status %s", wrote.aside, place, model.RouteNoHolder)
		}
	}
	if wrote.asides() && !slices.Contains(got, wrote.aside) {
		t.Errorf("the walk does not answer %s, which the writer took out of the filter after its first page", wrote.aside)
	}
	requireNoNextLink(t, "the last page", walk.responses[len(walk.responses)-1])
	t.Logf("%d keys in %d pages, each once in its order; the writer moved %s and %s, created %s, closed %s and set %q aside",
		len(got), len(walk.responses), wrote.statusMoved, wrote.rankMoved, wrote.created, wrote.closed, wrote.aside)
	return walk
}

func (w *continuedWalks) whole(t *testing.T, send pageSender, filters url.Values) []string {
	t.Helper()
	target := "/api/v2/projects/" + w.project + "/issues?limit=250&" + filters.Encode()
	resp := send(t, target)
	if resp.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", target, resp.Code, resp.Body.String())
	}
	return pageKeys(apitest.DecodeV2IssueListPage(t, resp))
}

// TestAContinuedListAnswersEachIssueOnceInItsOrderThoughWritersChangeIt walks continued lists to
// their end over the lists of newContinuedWalks. Each walk, on GET /api/v2/issues?project=PS and on
// GET /api/v2/projects/PS/issues, records the whole list of its filters without continuation in one
// request with limit=250 just before its first page, asserts it holds more than three pages, reads
// a first page with continuation=true and follows each Link target unchanged. Between its pages a
// writer changes an unread issue's status and moves another unread issue's rank, each into a page
// already read (the list as it stands shows it there right after its write), creates an issue of
// the list through the API, and closes an unread issue, which takes it out of status= and
// open=true, each at the first boundary whose unread issues allow it, and all of them before the
// last page. The joined pages hold each key of the recorded list once, in its order, and no other
// key; the closed issue shows done at its place; the created issue is on no page; the last page
// carries no rel="next". Under route_status=live the writer also lets an unread issue's route
// lapse, which then answers at its place with its reach of now, no_holder; under pinned=true it
// unpins one, which still answers. key= names 99 of PS's keys and the key the create takes. Its
// negative control pages the plain list by offset with the same writer, which repeats or skips a
// key.
func TestAContinuedListAnswersEachIssueOnceInItsOrderThoughWritersChangeIt(t *testing.T) {
	t.Parallel()
	w := newContinuedWalks(t)
	narrow, own := w.whole(t, w.asReader, url.Values{"advances": {w.advances}}), w.whole(t, w.asReader, url.Values{"advances": {w.advances}, "own": {"true"}})
	if slices.Equal(narrow, own) {
		t.Fatalf("advances= and advances= with own=true answer the same %d issues, so the two walks would read one list", len(own))
	}
	for _, row := range []continuedWalkRow{
		{"route_status=live", url.Values{"route_status": {model.RouteLive}}, 4, w.asReader},
		{"pinned=true", url.Values{"pinned": {"true"}}, 4, w.asReader},
		{"ancestor=", url.Values{"ancestor": {w.anchor}}, 4, w.asReader},
		{"parent=", url.Values{"parent": {w.anchor}}, 4, w.asReader},
		{"key=", url.Values{"key": w.keys[:99]}, 4, w.asReader},
		{"the plain list", url.Values{}, 25, w.asReader},
		{"moved=true", url.Values{"moved": {"true"}}, 25, w.asReader},
		{"a read-only broker token", url.Values{}, 25, w.readOnly},
		{"status=", url.Values{"status": {"backlog", "todo"}}, 4, w.asReader},
		{"open=true", url.Values{"open": {"true"}}, 4, w.asReader},
		{"priority=", url.Values{"priority": {walkPriority}}, 4, w.asReader},
		{"advances=", url.Values{"advances": {w.advances}}, 4, w.asReader},
		{"advances= with own=true", url.Values{"advances": {w.advances}, "own": {"true"}}, 4, w.asReader},
		{"label=", url.Values{"label": {walkLabel}}, 4, w.asReader},
	} {
		for _, on := range w.routes() {
			t.Run(row.name+" on "+on.name, func(t *testing.T) { w.walk(t, row, on) })
		}
	}

	t.Run("negative control: the same paging by offset", func(t *testing.T) {
		const limit = 25
		listTarget := "/api/v2/issues?project=" + w.project
		kept := pageKeys(apitest.DecodeV2IssueListPage(t, w.asReader(t, targetWith(t, listTarget, "limit", "250"))))
		var got []string
		wrote := &walkWrites{filters: url.Values{"project": {w.project}}, send: w.asReader, listTarget: listTarget, kept: kept}
		for offset := 0; ; offset += limit {
			resp := w.asReader(t, fmt.Sprintf("%s&limit=%d&offset=%d", listTarget, limit, offset))
			if resp.Code != http.StatusOK {
				t.Fatalf("offset %d: status=%d body=%s", offset, resp.Code, resp.Body.String())
			}
			page := pageKeys(apitest.DecodeV2IssueListPage(t, resp))
			got = append(got, page...)
			if len(page) < limit {
				break
			}
			if !wrote.done() {
				w.write(t, wrote, len(got))
			}
		}
		if !wrote.done() {
			t.Fatalf("by the last offset page the writer had moved %q's status and %q's rank, created %q and closed %q, and no unread issue allowed the rest",
				wrote.statusMoved, wrote.rankMoved, wrote.created, wrote.closed)
		}
		seen := map[string]int{}
		for _, key := range got {
			seen[key]++
		}
		var repeated, skipped []string
		for key, count := range seen {
			if count > 1 {
				repeated = append(repeated, key)
			}
		}
		for _, key := range kept {
			if seen[key] == 0 {
				skipped = append(skipped, key)
			}
		}
		if len(repeated) == 0 && len(skipped) == 0 {
			t.Errorf("paging by offset with the same writer answered each of the %d recorded keys once: the walk's check would not tell a continuation from an offset", len(kept))
		} else {
			t.Logf("paging by offset with the same writer repeats %v and skips %v of the %d keys recorded before its first page, as it must", repeated, skipped, len(kept))
		}
	})
}

// TestAContinuedBoardFilterAnswersEachIssueOnceThoughWritersChangeIt walks the list of each of the
// Board's filters as TestAContinuedListAnswersEachIssueOnceInItsOrderThoughWritersChangeIt walks
// the others, in sort=status and in sort=rank, where only the rank move crosses a page already
// read. Each filter leaves out an issue of the project, and between pages the writer also takes an
// unread issue out of the filter: it deletes the issue's ask, reads it as the reader, claims it or
// hangs it under another. claim=takeable keeps the issues of a session the listener does not list,
// which claim=unclaimed leaves out. roots=true answers, for a reader who may not read the parent of
// an issue, that issue as a root, and not for the writer, who may.
func TestAContinuedBoardFilterAnswersEachIssueOnceThoughWritersChangeIt(t *testing.T) {
	t.Parallel()
	w := newContinuedWalks(t)
	filters := []continuedWalkRow{
		{name: "q=", filters: url.Values{"q": {walkWord}}},
		{name: "open_asks=true", filters: url.Values{"open_asks": {"true"}}},
		{name: "unread=true", filters: url.Values{"unread": {"true"}}},
		{name: "claim=takeable", filters: url.Values{"claim": {"takeable"}}},
		{name: "claim=unclaimed", filters: url.Values{"claim": {"unclaimed"}}},
		{name: "roots=true", filters: url.Values{"roots": {"true"}}},
	}
	for _, filter := range filters {
		if kept := w.whole(t, w.asReader, filter.filters); len(kept) == len(w.keys) {
			t.Errorf("%s keeps every issue of the project, so its walks would show nothing of the filter", filter.name)
		}
	}
	takeable, unclaimed := w.whole(t, w.asReader, url.Values{"claim": {"takeable"}}), w.whole(t, w.asReader, url.Values{"claim": {"unclaimed"}})
	if len(takeable) <= len(unclaimed) {
		t.Errorf("claim=takeable keeps %d issues and claim=unclaimed %d, want more, those of the session that is gone", len(takeable), len(unclaimed))
	}
	if slices.Contains(w.whole(t, signedInAs(w.handler, w.writer), url.Values{"roots": {"true"}}), w.orphan) {
		t.Errorf("roots=true answers %s to the writer, who may read its parent", w.orphan)
	}
	for _, filter := range filters {
		for _, sort := range []string{"status", "rank"} {
			for _, on := range w.routes() {
				row := continuedWalkRow{name: filter.name, filters: maps.Clone(filter.filters), limit: 4, send: w.asReader}
				row.filters["sort"] = []string{sort}
				t.Run(filter.name+" by "+sort+" on "+on.name, func(t *testing.T) {
					walk := w.walk(t, row, on)
					if !filter.filters.Has("roots") {
						return
					}
					if place := slices.Index(walk.keys(), w.orphan); place < 0 || walk.items[place].Parent != nil {
						t.Errorf("%s, whose parent the reader may not read, stands at place %d of the walk, want it as a root", w.orphan, place)
					}
				})
			}
		}
	}
}

// TestAContinuedRefWalkAnswersBothIssuesItNames walks ref= of a number that two issues link, one as
// GitHub's issue and one as its pull request, on GET /api/v2/issues at limit=1: two pages, between which the second issue's status puts it
// ahead of the first, and each issue answers once, in the order of the first page's list.
func TestAContinuedRefWalkAnswersBothIssuesItNames(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "REF")
	first, second := testserver.CreateProjectIssue(t, handler, "REF", "Named first", ""), testserver.CreateProjectIssue(t, handler, "REF", "Named second", "")
	testserver.CreateProjectIssue(t, handler, "REF", "Not named", "")
	apitest.SeedExec(t, database, "link two issues to one number", `
		insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/owner/repo/issues/7', 'url'), ($2, 'https://github.com/owner/repo/pull/7', 'url')`, first, second)
	apitest.SeedExec(t, database, "give the two issues statuses in turn", `update issues set status = case when key = $1 then 'backlog' else 'todo' end where key = any($2::text[])`, first, []string{first, second})
	send := signedInAs(handler, "alice")
	const list = "/api/v2/issues?ref=owner%2Frepo%237"
	recorded := pageKeys(apitest.DecodeV2IssueListPage(t, send(t, list+"&limit=250")))
	if !slices.Equal(recorded, []string{first, second}) {
		t.Fatalf("ref= names %v, want %s and then %s", recorded, first, second)
	}
	walk := walkContinuedList(t, send, list+"&limit=1&continuation=true", func([]string) {
		apitest.SeedExec(t, database, "put the second issue ahead of the first", `update issues set status = 'triage' where key = $1`, second)
		if today := pageKeys(apitest.DecodeV2IssueListPage(t, send(t, list+"&limit=250"))); !slices.Equal(today, []string{second, first}) {
			t.Fatalf("after the writer's change ref= names %v, want %s first", today, second)
		}
	})
	if got := walk.keys(); !slices.Equal(got, recorded) || len(walk.responses) != 2 {
		t.Errorf("the walk's %d pages answer %v, want %v in two pages", len(walk.responses), got, recorded)
	}
}
