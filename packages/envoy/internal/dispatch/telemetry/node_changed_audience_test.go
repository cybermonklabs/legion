package telemetry_test

import (
	"fmt"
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

func conversationTreeEvents(project, marker string, first int64, author, editor model.Actor) []treeEvent {
	issue := project + "-1"
	id := func(n int) string { return fmt.Sprintf("%s-0000-4000-8000-%012d", marker, n) }
	requirement, check, source := "dispatch://requirement/"+id(1), "dispatch://check/"+id(2), "dispatch://"+issue+"/message/"+id(3)
	settled := "settled"
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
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
	return []treeEvent{
		{first, project, model.NodeChangedEventType, written, author},
		{first + 1, project, model.NodeChangedEventType, edited, editor},
		{first + 2, project, "ask.opened", ask(4, requirement), author},
		{first + 3, project, "ask.opened", ask(5, ""), author},
		{first + 4, project, "comment.created", comment(6, check), author},
		{first + 5, project, "comment.created", comment(7, ""), author},
	}
}

// The conversation tree's events of a private project's issue reach no view legion_reader reads,
// and those of a public project's issue reach events.dispatch_events_public. Each event goes as
// Dispatch's outbox sends it (outbox.Envelope, on each subject it names) through NATS into the
// store: two node.changed, and an ask.opened and a comment.created each under a node of the tree
// and under none, on issue NAPUB-1 of a public project and on NAPRIV-1 of a private one. Each
// envelope reaches events.bus on each subject outbox.Envelope names, the project's form of the
// issue's subject among them, and each event reaches events.dispatch_events under its project. No
// row of any table or view legion_reader reads (TestTheReaderRolesReadTheStoreUnderTheirLimits's
// list, a view of parameters read at its sample arguments) names NAPRIV or holds an id or address
// of NAPRIV-1's tree, matched over the whole row; legion_reader reads each of NAPUB-1's events in
// events.dispatch_events_public, with its words and the ids and addresses it names, and tells who
// changed a node (actor_kind, actor_id) from who wrote it first (the payload's author). Controls: the
// same match over events.dispatch_events, as the admin reads it, finds each of NAPRIV-1's events,
// and over events.bus each of their envelopes, so the match can fail; and with the view's project
// rule taken out, legion_reader's own match finds each of NAPRIV-1's events.
//
//nolint:paralleltest // migratedStore leases one shared event store and refuses concurrent tests.
func TestTheConversationTreesEventsOfAPrivateProjectReachNoViewLegionReaderReads(t *testing.T) {
	store := migratedStore(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "NAPUB", EventID: 1, Visibility: model.ProjectPublic}, {Project: "NAPRIV", EventID: 1, Visibility: model.ProjectPrivate}}); err != nil {
		t.Fatal(err)
	}
	public := conversationTreeEvents("NAPUB", "0a0a0a0a", 97101, model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "session", ID: "ses_napub02"})
	private := conversationTreeEvents("NAPRIV", "0b0b0b0b", 97201, model.Actor{Kind: "session", ID: "ses_napriv01"}, model.Actor{Kind: "user", ID: "bob"})
	sent := map[string][]string{}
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
	typed := store.Query(t, telemetrytest.Admin, "SELECT event_id, groupUniqArray(project_key) FROM events.dispatch_events WHERE event_id BETWEEN 97101 AND 97206 GROUP BY event_id ORDER BY event_id")
	want = want[:0]
	for _, event := range slices.Concat(public, private) {
		want = append(want, fmt.Sprintf("%d\t['%s']", event.id, event.project))
	}
	if typed != strings.Join(want, "\n") {
		t.Fatalf("events.dispatch_events holds\n%s\nwant each event under its project, so a view's want of a row is its rule's doing:\n%s", typed, strings.Join(want, "\n"))
	}

	const privateRow = "positionCaseInsensitive(row, 'napriv') > 0 OR position(row, '0b0b0b0b') > 0"
	matched := func(login telemetry.Login, table, id, where string) string {
		t.Helper()
		return store.Query(t, login, "SELECT arrayStringConcat(arraySort(groupUniqArray(toString(id))), ',') FROM (SELECT "+id+
			" AS id, formatRowNoNewline('TSV', *) AS row FROM events."+table+") WHERE "+where)
	}
	if seen := matched(telemetrytest.Reader, "dispatch_events_public", "event_id", privateRow); seen != "" {
		t.Errorf("legion_reader reads events %s of private NAPRIV-1 in events.dispatch_events_public, want none", seen)
	}
	if seen := matched(telemetrytest.Reader, "dispatch_events_public", "event_id", "positionCaseInsensitive(row, 'napub') > 0 AND position(row, '0a0a0a0a') > 0"); seen != ids(public) {
		t.Errorf("legion_reader reads events %q of public NAPUB-1, with their words and ids, in events.dispatch_events_public, want %s", seen, ids(public))
	}
	actors := store.Query(t, telemetrytest.Reader, `SELECT DISTINCT event_id, actor_kind, actor_id,
		if(type = 'node.changed', JSONExtractString(payload, 'nodes', 1, 'author', 'kind'), JSONExtractString(payload, 'author', 'kind')),
		if(type = 'node.changed', JSONExtractString(payload, 'nodes', 1, 'author', 'id'), JSONExtractString(payload, 'author', 'id'))
		FROM events.dispatch_events_public WHERE event_id BETWEEN 97101 AND 97106 ORDER BY event_id`)
	want = want[:0]
	for _, event := range public {
		want = append(want, fmt.Sprintf("%d\t%s\t%s\tuser\talice", event.id, event.actor.Kind, event.actor.ID))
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

	tables := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT name FROM system.tables WHERE database = 'events' AND engine != 'MaterializedView' ORDER BY name"))
	arguments, problems := sampleArguments(t, store)
	for _, problem := range problems {
		t.Error(problem)
	}
	var read []string
	for _, table := range tables {
		if slices.Contains(readerWithheld, table) {
			continue
		}
		read = append(read, table)
		if rows := store.Query(t, telemetrytest.Reader, "SELECT row FROM (SELECT formatRowNoNewline('TSV', *) AS row FROM events."+table+arguments[table]+") WHERE "+privateRow+" LIMIT 5"); rows != "" {
			t.Errorf("legion_reader reads rows of private NAPRIV-1 in events.%s:\n%s", table, rows)
		}
	}
	if !slices.Contains(read, "dispatch_events_public") || !slices.Contains(read, "dispatch_records_public") {
		t.Fatalf("UNKNOWN: the tables legion_reader reads, %v, lack events.dispatch_events_public or events.dispatch_records_public, so the search read the wrong store", read)
	}
	t.Logf("legion_reader's %d tables and views hold no row of NAPRIV-1: %s", len(read), strings.Join(read, " "))
}
