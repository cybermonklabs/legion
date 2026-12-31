package telemetry_test

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

type treeEvent struct {
	id      int64
	project string
	kind    string
	payload any
	actor   model.Actor
}

// treeEventsAt is when the fixture's issue says it was filed and its asks and comments say they were
// written.
var treeEventsAt = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

// conversationTreeEvents are the filing of project's issue <project>-1 (issue.created, event first),
// which gives the issue a life the stored timeline computes its segments in, and the events of its
// conversation tree (first+1 to first+6).
func conversationTreeEvents(project, marker string, first int64, author, editor model.Actor) []treeEvent {
	issue := project + "-1"
	id := func(n int) string { return fmt.Sprintf("%s-0000-4000-8000-%012d", marker, n) }
	requirement, check, source := "dispatch://requirement/"+id(1), "dispatch://check/"+id(2), "dispatch://"+issue+"/message/"+id(3)
	settled := "settled"
	at := treeEventsAt
	written := model.NodeChangedEventPayload{ByPerson: author.Kind == "user", Nodes: []model.ChangedNode{
		{Address: requirement, Kind: "requirement", Text: project + " requirement: writes keep their order.", Under: source,
			StateAfter: settled, Act: model.NodeActAccepted, Author: author},
		{Address: check, Kind: "check", Text: project + " check: two writes read back in order.", Under: requirement,
			StateAfter: settled, Act: model.NodeActAccepted, Author: author,
			Fields: map[string]string{"when": "after_merge", "surface": "api"}, Serves: []string{requirement}},
	}}
	edited := model.NodeChangedEventPayload{ByPerson: editor.Kind == "user", Nodes: []model.ChangedNode{
		{Address: requirement, Kind: "requirement", Text: project + " requirement: every write keeps its order.", Under: source,
			StateBefore: &settled, StateAfter: settled, Act: model.NodeActEdited, Author: author},
	}}
	ask := func(n int, under string) model.AskEventPayload {
		return model.AskEventPayload{Ask: model.Ask{ID: id(n), IssueKey: &issue, Author: author, Kind: "question",
			Question: project + " question: keep the order?", State: "open", CreatedAt: at}, Under: under}
	}
	comment := func(n int, under string) model.CommentEventPayload {
		return model.CommentEventPayload{Comment: model.Comment{ID: id(n), IssueKey: &issue, Author: author,
			Body: project + " comment: the order matters.", CreatedAt: at}, Under: under}
	}
	filed := map[string]any{"key": issue, "title": project + " issue: writes keep their order.", "status": "todo", "labels": []string{},
		"blocked_by": []string{}, "assignee": "", "created_at": at.Format(time.RFC3339)}
	return []treeEvent{
		{first, project, "issue.created", filed, author},
		{first + 1, project, model.NodeChangedEventType, written, author},
		{first + 2, project, model.NodeChangedEventType, edited, editor},
		{first + 3, project, "ask.opened", ask(4, requirement), author},
		{first + 4, project, "ask.opened", ask(5, ""), author},
		{first + 5, project, "comment.created", comment(6, check), author},
		{first + 6, project, "comment.created", comment(7, ""), author},
	}
}

// readerField is a field of an event's row in events.dispatch_events_public where a reader finds
// what the event says: the expression that reads it, which names it, and the value the fixture wrote.
type readerField struct{ read, want string }

// readerFields are event's fields where a reader finds them: its type and issue; for the issue's
// filing, each of its words (key, title, status, filing time); for a node.changed, each node's
// address, kind, words, the node it stands under, its fields and the nodes it serves; for an ask,
// its id, question and the node it was written under; for a comment, its id, body and that node.
func readerFields(t *testing.T, event treeEvent) []readerField {
	t.Helper()
	fields := []readerField{{"type", event.kind}, {"issue_key", event.project + "-1"}}
	switch payload := event.payload.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(payload)) {
			if word, ok := payload[key].(string); ok {
				fields = append(fields, readerField{"JSONExtractString(payload, '" + key + "')", word})
			}
		}
	case model.NodeChangedEventPayload:
		for i, node := range payload.Nodes {
			at := fmt.Sprintf("JSONExtractString(payload, 'nodes', %d, ", i+1)
			fields = append(fields, readerField{at + "'address')", node.Address}, readerField{at + "'kind')", node.Kind},
				readerField{at + "'text')", node.Text}, readerField{at + "'under')", node.Under})
			for _, key := range slices.Sorted(maps.Keys(node.Fields)) {
				fields = append(fields, readerField{at + "'fields', '" + key + "')", node.Fields[key]})
			}
			fields = append(fields, readerField{fmt.Sprintf("arrayStringConcat(JSONExtract(payload, 'nodes', %d, 'serves', 'Array(String)'), ' ')", i+1), strings.Join(node.Serves, " ")})
		}
	case model.AskEventPayload:
		fields = append(fields, readerField{"JSONExtractString(payload, 'id')", payload.ID},
			readerField{"JSONExtractString(payload, 'question')", payload.Question}, readerField{"JSONExtractString(payload, 'under')", payload.Under})
	case model.CommentEventPayload:
		fields = append(fields, readerField{"JSONExtractString(payload, 'id')", payload.ID},
			readerField{"JSONExtractString(payload, 'body')", payload.Body}, readerField{"JSONExtractString(payload, 'under')", payload.Under})
	default:
		t.Fatalf("event %d's payload is a %T, whose fields the test does not name", event.id, payload)
	}
	return fields
}

// treeArguments gives each parameterized view of reads, the tables legion_reader reads, the
// argument list that reaches NAPRIV-1's events: its issue pattern, project and issue name NAPRIV-1,
// and its time bounds, since and until, hold the fixture's events, with each instant (at) at until.
// A view that takes a repository shows that repository's rows, and no event of the fixture names a
// repository, so no argument can show NAPRIV-1's rows in it: it reads the sample values
// (sampleValues) there, as TestTheReaderRolesReadTheStoreUnderTheirLimits does, and blind names it
// with its parameters. A parameter of a name and type this list gives no argument is a problem of
// its view, which is not in arguments.
func treeArguments(t *testing.T, store *telemetrytest.Store, reads []string, since, until time.Time) (arguments map[string]string, blind, problems map[string][]string) {
	t.Helper()
	bound := func(at time.Time) string { return "'" + at.UTC().Format(time.DateTime) + "'" }
	values := map[string]string{
		"issues String": "'NAPRIV-%'", "issues Array(Tuple(String, String))": "[('NAPRIV', 'NAPRIV-1')]",
		"project String": "'NAPRIV'", "issue_key String": "'NAPRIV-1'",
		"since DateTime64(3, 'UTC')": bound(since), "until DateTime64(3, 'UTC')": bound(until), "first_hour DateTime('UTC')": bound(since.Truncate(time.Hour)),
		"at DateTime64(3, 'UTC')": bound(until), "at DateTime64(9, 'UTC')": bound(until),
		"repository String": sampleValues["String"], "required Array(String)": sampleValues["Array(String)"],
	}
	lists, takes := map[string][]string{}, map[string][]string{}
	problems = map[string][]string{}
	for _, parameter := range viewParameters(t, store) {
		if !slices.Contains(reads, parameter.view) {
			continue
		}
		takes[parameter.view] = append(takes[parameter.view], parameter.name)
		value, ok := values[parameter.name+" "+parameter.kind]
		if !ok {
			problems[parameter.view] = append(problems[parameter.view], fmt.Sprintf("events.%s takes %s of type %s, for which the search has no argument that reaches NAPRIV-1's events, so it does not read the view",
				parameter.view, parameter.name, parameter.kind))
			continue
		}
		lists[parameter.view] = append(lists[parameter.view], parameter.name+" = "+value)
	}
	arguments, blind = map[string]string{}, map[string][]string{}
	for view, list := range lists {
		if _, refused := problems[view]; refused {
			continue
		}
		arguments[view] = "(" + strings.Join(list, ", ") + ")"
		if slices.Contains(takes[view], "repository") {
			blind[view] = takes[view]
		}
	}
	return arguments, blind, problems
}

// refreshFirst are the refreshable views that feed others, in the order they do: the two that write
// the change log the timeline and CI refreshes read, then the timeline's rows, the CI rows, and the
// visit segments, which read both. Any other refreshable view of the store runs after them.
var refreshFirst = []string{timelineReconcile, ciDue, timelineRefresh, ciRefresh, segmentsRefresh}

// refreshableViews lists the store's refreshable views as system.view_refreshes gives them, those of
// refreshFirst in its order and the others after them by name.
func refreshableViews(t *testing.T, store *telemetrytest.Store) []string {
	t.Helper()
	views := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT view FROM system.view_refreshes WHERE database = 'events' ORDER BY view"))
	if len(views) == 0 {
		t.Fatal("UNKNOWN: system.view_refreshes lists no refreshable view of events, so the search would read each stored table as the migrations left it")
	}
	rank := func(view string) int {
		if i := slices.Index(refreshFirst, view); i >= 0 {
			return i
		}
		return len(refreshFirst)
	}
	slices.SortStableFunc(views, func(a, b string) int { return cmp.Compare(rank(a), rank(b)) })
	return views
}

// refreshedTables gives the tables the refreshable views write (the TO table of each one's
// statement), split in two: the stored tables, which a refresh alone writes, and the logs, which a
// materialized view of an insert writes too, so that a row there tells nothing of a refresh.
func refreshedTables(t *testing.T, store *telemetrytest.Store, refreshes []string) (stored, logs []string) {
	t.Helper()
	target := regexp.MustCompile("^CREATE MATERIALIZED VIEW \\S+ .*?\\bTO\\s+(?:`?events`?\\.)?`?(\\w+)`?")
	byInsert := map[string]bool{}
	var tables []string
	for line := range strings.Lines(store.Query(t, telemetrytest.Admin, "SELECT name, create_table_query FROM system.tables WHERE database = 'events' AND engine = 'MaterializedView' ORDER BY name")) {
		name, statement, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		written := target.FindStringSubmatch(statement)
		switch {
		case !slices.Contains(refreshes, name):
			if written != nil {
				byInsert[written[1]] = true
			}
		case written == nil:
			t.Fatalf("UNKNOWN: the statement of refreshable events.%s names no table it writes: %s", name, statement)
		case !slices.Contains(tables, written[1]):
			tables = append(tables, written[1])
		}
	}
	for _, table := range tables {
		if byInsert[table] {
			logs = append(logs, table)
		} else {
			stored = append(stored, table)
		}
	}
	return stored, logs
}

func conversationRefreshIDs(t *testing.T, store *telemetrytest.Store) map[string][]string {
	t.Helper()
	store.FlushLogs(t)
	rows := store.Query(t, telemetrytest.Admin, "SELECT DISTINCT splitByChar(' ', log_comment)[3], query_id FROM system.query_log "+
		"WHERE type = 'QueryFinish' AND query_kind = 'Insert' AND exception_code = 0 AND startsWith(log_comment, 'refresh of events.') ORDER BY 1, 2")
	ids := map[string][]string{}
	for line := range strings.Lines(rows) {
		table, id, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		view, inEvents := strings.CutPrefix(table, "events.")
		if !ok || !inEvents || view == "" || id == "" {
			t.Fatalf("invalid refresh completion: %q", line)
		}
		ids[view] = append(ids[view], id)
	}
	return ids
}

// unreachableStores names each stored table that NAPRIV-1's events cannot reach, with the reason.
var unreachableStores = map[string]string{
	"issue_blocker_wait_rows":    "it holds an issue's waits on the issues its blocked_by names, and NAPRIV-1's names none",
	"issue_blocked_by_edge_rows": "it holds the edges of an issue's blocked_by and of its pull requests' waits, and NAPRIV-1 has neither",
}

// The conversation tree's events of a private project's issue reach no view legion_reader reads,
// and those of a public project's issue reach events.dispatch_events_public. Each event goes as
// Dispatch's outbox sends it (outbox.Envelope, on each subject it names) through NATS into the
// store: the issue's filing (issue.created), then two node.changed, and an ask.opened and a
// comment.created each under a node of the tree and under none, on issue NAPUB-1 of a public
// project and on NAPRIV-1 of a private one. Each envelope reaches events.bus on each subject
// outbox.Envelope names, the project's form of the issue's subject among them, and each event
// reaches events.dispatch_events under its project. Each refreshable view of the store
// (system.view_refreshes) is held from the start and then run once, in the order they feed each
// other (refreshFirst), so each stored table holds the fixture before the search reads it; as the
// admin reads them, a table a refresh alone writes holds rows of NAPRIV-1, and the test names each
// such table that holds none with the reason (unreachableStores). No row of any table or view
// legion_reader reads (TestTheReaderRolesReadTheStoreUnderTheirLimits's list) names NAPRIV or holds
// an id or address of NAPRIV-1's tree, matched over the whole row; a view of parameters is read at
// arguments that reach NAPRIV-1's events (treeArguments): issue pattern NAPRIV-%, project NAPRIV,
// issue NAPRIV-1, and time bounds that hold the fixture's events. A view of a repository's rows
// cannot show them, as no event of the fixture names a repository, and the test names each such
// view. legion_reader reads each of NAPUB-1's events in
// events.dispatch_events_public with the words, ids and addresses the fixture wrote in the payload
// fields where a reader finds them (readerFields): each node's text, the ask's question, the
// comment's body. It tells who changed a node (actor_kind, actor_id) from who wrote it first (the
// payload's author). Controls: the same match over events.dispatch_events, as the admin reads it,
// finds each of NAPRIV-1's events, and over events.bus each of their envelopes, so the match can
// fail; and with the view's project rule taken out, legion_reader's own match finds each of
// NAPRIV-1's events.
//
//nolint:paralleltest // migratedStore leases one shared event store and refuses concurrent tests.
func TestTheConversationTreesEventsOfAPrivateProjectReachNoViewLegionReaderReads(t *testing.T) {
	store := migratedStore(t)
	if !store.HoldsViews() {
		t.Fatal("the conversation trees fixture must hold its refreshable views at startup")
	}
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "NAPUB", EventID: 1, Visibility: model.ProjectPublic}, {Project: "NAPRIV", EventID: 1, Visibility: model.ProjectPrivate}}); err != nil {
		t.Fatal(err)
	}
	refreshes := refreshableViews(t, store)
	public := conversationTreeEvents("NAPUB", "0a0a0a0a", 97100, model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "session", ID: "ses_napub02"})
	private := conversationTreeEvents("NAPRIV", "0b0b0b0b", 97200, model.Actor{Kind: "session", ID: "ses_napriv01"}, model.Actor{Kind: "user", ID: "bob"})
	sent, begun := map[string][]string{}, time.Now().UTC()
	for _, event := range slices.Concat(public, private) {
		issue := event.project + "-1"
		publish := dispatchEventBy(t, event.id, event.project, issue, event.kind, event.payload, event.actor)
		messages, err := publish.Messages()
		if err != nil {
			t.Fatal(err)
		}
		var subjects []string
		for _, message := range messages {
			subjects = append(subjects, message.Subject)
		}
		if projectForm := contracts.DispatchIssueSubject(event.project, issue, event.kind); !slices.Contains(subjects, projectForm) {
			t.Errorf("the outbox sends event %d on %v, without the project's form of its issue's subject, %s", event.id, subjects, projectForm)
		}
		slices.Sort(subjects)
		sent[fmt.Sprint(event.id)] = subjects
		telemetrytest.Direct(t, store, publish)
	}
	store.Settle(t)

	ids := func(events []treeEvent) string {
		var named []string
		for _, event := range events {
			named = append(named, fmt.Sprint(event.id))
		}
		return strings.Join(named, ",")
	}
	stored := store.Query(t, telemetrytest.Admin, "SELECT event_id, arrayStringConcat(arraySort(groupUniqArray(subject)), ' ') FROM (SELECT JSONExtractString(body, 'source_event_id') AS event_id, subject FROM events.bus WHERE event_id IN ('"+
		strings.ReplaceAll(ids(public)+","+ids(private), ",", "','")+"')) GROUP BY event_id ORDER BY event_id")
	var want []string
	for _, event := range slices.Concat(public, private) {
		want = append(want, fmt.Sprint(event.id)+"\t"+strings.Join(sent[fmt.Sprint(event.id)], " "))
	}
	if stored != strings.Join(want, "\n") {
		t.Errorf("events.bus holds the envelopes on\n%s\nwant each on the subjects the outbox sent it on\n%s", stored, strings.Join(want, "\n"))
	}
	typed := store.Query(t, telemetrytest.Admin, "SELECT event_id, groupUniqArray(project_key) FROM events.dispatch_events WHERE event_id BETWEEN 97100 AND 97206 GROUP BY event_id ORDER BY event_id")
	want = want[:0]
	for _, event := range slices.Concat(public, private) {
		want = append(want, fmt.Sprintf("%d\t['%s']", event.id, event.project))
	}
	if typed != strings.Join(want, "\n") {
		t.Fatalf("events.dispatch_events holds\n%s\nwant each event under its project, so a view's want of a row is its rule's doing:\n%s", typed, strings.Join(want, "\n"))
	}
	since, until := begun, time.Now().UTC()
	if treeEventsAt.Before(since) {
		since = treeEventsAt
	}
	if treeEventsAt.After(until) {
		until = treeEventsAt
	}
	since, until = since.Add(-24*time.Hour), until.Add(24*time.Hour)
	if outside := store.Query(t, telemetrytest.Admin, fmt.Sprintf("SELECT arrayStringConcat(arraySort(groupUniqArray(toString(event_id))), ',') FROM events.dispatch_events "+
		"WHERE event_id BETWEEN 97100 AND 97206 AND NOT (least(issued_at, written_at) >= '%s' AND greatest(issued_at, written_at) < '%s')", since.Format(time.DateTime), until.Format(time.DateTime))); outside != "" {
		t.Fatalf("UNKNOWN: the time bounds %s and %s do not hold events %s of the fixture, so a view read between them cannot show them", since, until, outside)
	}

	const privateRow = "positionCaseInsensitive(row, 'napriv') > 0 OR position(row, '0b0b0b0b') > 0"
	needViews(t, store, refreshes...)
	before := conversationRefreshIDs(t, store)
	for _, view := range refreshes {
		if view == "tree_fact_rows_refresh" {
			continue
		}
		refreshView(t, store, view)
	}
	completed := conversationRefreshIDs(t, store)
	for _, view := range refreshes {
		var newIDs []string
		for _, id := range completed[view] {
			if !slices.Contains(before[view], id) {
				newIDs = append(newIDs, id)
			}
		}
		if len(newIDs) != 1 {
			t.Errorf("events.%s completed %d successful refreshes after the fixture was inserted, want 1: %v", view, len(newIDs), newIDs)
		}
	}
	snapshots, logs := refreshedTables(t, store, refreshes)
	var holding []string
	for _, table := range snapshots {
		if held := store.Query(t, telemetrytest.Admin, "SELECT count() FROM (SELECT formatRowNoNewline('TSV', *) AS row FROM events."+table+") WHERE "+privateRow); held != "0" {
			holding = append(holding, table+" ("+held+")")
		} else if reason, ok := unreachableStores[table]; ok {
			t.Logf("events.%s holds no row of NAPRIV-1 after its refresh: %s", table, reason)
		} else {
			t.Errorf("events.%s, which a refresh alone writes, holds no row of NAPRIV-1 after the refreshes, and the test names no reason the fixture cannot reach it", table)
		}
	}
	for _, table := range logs {
		t.Logf("events.%s, which a refresh writes, is written at each insert too, so its rows of NAPRIV-1 tell nothing of the refreshes", table)
	}
	if len(holding) == 0 {
		t.Fatalf("UNKNOWN: no table the refreshes alone write, of %v, holds a row of NAPRIV-1 after them, so the search cannot see a stored view show one", snapshots)
	}
	t.Logf("after the refreshes %s, the admin reads rows of NAPRIV-1 in %s", strings.Join(refreshes, " "), strings.Join(holding, " "))
	publicRoot := fmt.Sprintf("SELECT issue_key, root FROM events.issue_roots_public(issues = 'NAPUB-%%', at = '%s') WHERE issue_key = 'NAPUB-1'", until.Format(time.DateTime))
	if got, want := store.Query(t, telemetrytest.Reader, publicRoot), "NAPUB-1\tNAPUB-1"; got != want {
		t.Errorf("legion_reader reads the stored root of NAPUB-1 as %q, want %q", got, want)
	}
	matched := func(login telemetry.Login, table, id, where string) string {
		t.Helper()
		return store.Query(t, login, "SELECT arrayStringConcat(arraySort(groupUniqArray(toString(id))), ',') FROM (SELECT "+id+
			" AS id, formatRowNoNewline('TSV', *) AS row FROM events."+table+") WHERE "+where)
	}
	if seen := matched(telemetrytest.Reader, "dispatch_events_public", "event_id", privateRow); seen != "" {
		t.Errorf("legion_reader reads events %s of private NAPRIV-1 in events.dispatch_events_public, want none", seen)
	}
	for _, event := range public {
		fields := readerFields(t, event)
		reads := make([]string, len(fields))
		for i, field := range fields {
			reads[i] = field.read
		}
		row := store.Query(t, telemetrytest.Reader, fmt.Sprintf("SELECT DISTINCT %s FROM events.dispatch_events_public WHERE event_id = %d", strings.Join(reads, ", "), event.id))
		got := strings.Split(row, "\t")
		if row == "" || strings.Contains(row, "\n") || len(got) != len(fields) {
			t.Errorf("legion_reader reads event %d of public NAPUB-1 in events.dispatch_events_public as %q, want one row of %d fields", event.id, row, len(fields))
			continue
		}
		for i, field := range fields {
			if got[i] != field.want {
				t.Errorf("legion_reader reads event %d's %s in events.dispatch_events_public as %q, want %q", event.id, field.read, got[i], field.want)
			}
		}
	}
	actors := store.Query(t, telemetrytest.Reader, `SELECT DISTINCT event_id, actor_kind, actor_id,
		if(type = 'node.changed', JSONExtractString(payload, 'nodes', 1, 'author', 'kind'), JSONExtractString(payload, 'author', 'kind')),
		if(type = 'node.changed', JSONExtractString(payload, 'nodes', 1, 'author', 'id'), JSONExtractString(payload, 'author', 'id'))
		FROM events.dispatch_events_public WHERE event_id BETWEEN 97101 AND 97106 ORDER BY event_id`)
	want = want[:0]
	for _, event := range public {
		if event.kind != "issue.created" {
			want = append(want, fmt.Sprintf("%d\t%s\t%s\tuser\talice", event.id, event.actor.Kind, event.actor.ID))
		}
	}
	if actors != strings.Join(want, "\n") {
		t.Errorf("legion_reader reads who acted, then who wrote first, as\n%s\nwant\n%s", actors, strings.Join(want, "\n"))
	}
	if held := matched(telemetrytest.Admin, "dispatch_events", "event_id", privateRow); held != ids(private) {
		t.Errorf("control: the match finds events %q of NAPRIV-1 in events.dispatch_events, want %s, so it cannot tell a private row", held, ids(private))
	}
	if held := matched(telemetrytest.Admin, "bus", "JSONExtractString(body, 'source_event_id')", privateRow); held != ids(private) {
		t.Errorf("control: the match finds the envelopes of events %q of NAPRIV-1 in events.bus, want %s, so it cannot tell a private envelope", held, ids(private))
	}
	restore := changedView(t, store, "dispatch_events_public", "PREWHERE project_key IN (SELECT project_key FROM events.public_projects)", "PREWHERE project_key != ''")
	if seen := matched(telemetrytest.Reader, "dispatch_events_public", "event_id", privateRow); seen != ids(private) {
		t.Errorf("control: with events.dispatch_events_public's project rule taken out, legion_reader's match finds events %q of NAPRIV-1, want %s, so the view's rule is what keeps them out", seen, ids(private))
	}
	restore()

	var read, reached []string
	for _, table := range strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT name FROM system.tables WHERE database = 'events' AND engine != 'MaterializedView' ORDER BY name")) {
		if !slices.Contains(readerWithheld, table) {
			read = append(read, table)
		}
	}
	arguments, blind, problems := treeArguments(t, store, read, since, until)
	for _, table := range read {
		if problem, ok := problems[table]; ok {
			t.Error(strings.Join(problem, "; "))
			continue
		}
		if arguments[table] != "" && blind[table] == nil {
			reached = append(reached, table+arguments[table])
		}
		if rows := store.Query(t, telemetrytest.Reader, "SELECT row FROM (SELECT formatRowNoNewline('TSV', *) AS row FROM events."+table+arguments[table]+") WHERE "+privateRow+" LIMIT 5"); rows != "" {
			t.Errorf("legion_reader reads rows of private NAPRIV-1 in events.%s%s:\n%s", table, arguments[table], rows)
		}
	}
	if !slices.Contains(read, "dispatch_events_public") || !slices.Contains(read, "dispatch_records_public") {
		t.Fatalf("UNKNOWN: the tables legion_reader reads, %v, lack events.dispatch_events_public or events.dispatch_records_public, so the search read the wrong store", read)
	}
	if !slices.ContainsFunc(reached, func(view string) bool { return strings.HasPrefix(view, "issue_roots_public(") }) {
		t.Fatalf("UNKNOWN: the views of parameters legion_reader read at arguments that reach NAPRIV-1's events, %v, lack events.issue_roots_public, so the search read no view at NAPRIV-1's issue pattern", reached)
	}
	for _, view := range slices.Sorted(maps.Keys(blind)) {
		t.Logf("events.%s cannot show NAPRIV-1's rows: it takes %s, and shows one repository's rows, where no event of the fixture names a repository", view, strings.Join(blind[view], ", "))
	}
	t.Logf("legion_reader's %d tables and views hold no row of NAPRIV-1: %s", len(read), strings.Join(read, " "))
	t.Logf("%d views of parameters among them were read at arguments that reach NAPRIV-1's events: %s", len(reached), strings.Join(reached, " "))
}
