package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const payloadSession = "01a13dca-e979-7264-af32-f654ef57a6f5"

var payloadTarget = regexp.MustCompile(`(^|_)(targets?|route)$`)

// samplePayload gives a JSON value of a payload's type with a session in each place that can hold one: each actor,
// each target, each topic, and each text whose name speaks of a session, but for a session's title.
func samplePayload(typ reflect.Type, name string, depth int) any {
	switch {
	case depth > 12:
		return nil
	case typ.Kind() == reflect.Pointer:
		return samplePayload(typ.Elem(), name, depth)
	case typ == reflect.TypeFor[model.Actor]():
		return map[string]any{"kind": "session", "id": payloadSession, "act": map[string]any{"session": payloadSession}}
	case typ == reflect.TypeFor[time.Time]():
		return "2026-01-02T03:04:05Z"
	}
	switch typ.Kind() {
	case reflect.Struct:
		fields := map[string]any{}
		for field := range typ.Fields() {
			key, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			value := samplePayload(field.Type, key, depth+1)
			if embedded, ok := value.(map[string]any); ok && field.Anonymous && key == "" {
				maps.Copy(fields, embedded)
			} else if key != "" && key != "-" {
				fields[key] = value
			}
		}
		return fields
	case reflect.Slice:
		return []any{samplePayload(typ.Elem(), name, depth+1)}
	case reflect.Map:
		return map[string]any{}
	case reflect.String:
		switch {
		case strings.Contains(name, "session") && name != "session_title":
			return payloadSession
		case payloadTarget.MatchString(name):
			return "session:" + payloadSession
		case name == "topics":
			return contracts.AgentTopicPrefix + payloadSession
		}
		return "word"
	case reflect.Bool:
		return true
	case reflect.Int, reflect.Int32, reflect.Int64, reflect.Float64:
		return 1
	}
	return nil
}

// payloadSessions gives the path of each text that names the source's session.
func payloadSessions(value any, path string) []string {
	var found []string
	switch value := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			found = append(found, payloadSessions(value[key], path+"."+key)...)
		}
	case []any:
		for _, element := range value {
			found = append(found, payloadSessions(element, path+"[]")...)
		}
	case string:
		if strings.HasSuffix(value, payloadSession) {
			found = append(found, path)
		}
	}
	return found
}

// TestAReplicasPayloadNamesItsOwnSessions writes the replica's payload of each type of event that the server
// declares. Each session in it is the replica's, but where the event speaks of a row that all replicas share.
func TestAReplicasPayloadNamesItsOwnSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	prepareReplicas(t, database, 2, "issues")
	rows, err := database.Pool.Query(ctx, `select distinct m[1] from pg_proc p
		cross join lateral regexp_matches(p.prosrc, '''([a-z_]+[.][a-z_.]+)''', 'g') m where p.proname = 'events_row_security_stamp' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	image, _ := columnExpr("events", copyRules["events"], copyColumn{Name: "payload", UDT: "jsonb"})
	holders := map[string]bool{}
	for _, event := range types {
		stored, err := model.DecodeEventPayload(event, []byte("{}"))
		if err != nil {
			t.Errorf("read an empty payload of %s: %v", event, err)
			continue
		}
		typ := reflect.TypeOf(model.DecodedEventPayload(model.Event{Type: event, Payload: stored}))
		if typ.Kind() != reflect.Struct {
			continue
		}
		payload := samplePayload(typ, "", 0)
		named := payloadSessions(payload, "")
		if len(named) == 0 {
			continue
		}
		holders[event] = true
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var replica map[string]any
		if err := database.Pool.QueryRow(ctx, `select `+image+` from (select $2::text as type, $3::jsonb as payload) t`, 1, event, string(raw)).Scan(&replica); err != nil {
			t.Fatalf("write the replica's payload of %s: %v", event, err)
		}
		var want []string
		if slices.Contains(copySharedRowEvents, event) {
			want = named
		}
		if kept := payloadSessions(replica, ""); !slices.Equal(kept, want) {
			t.Errorf("the replica's %s names the source's session in %v, want it in %v", event, kept, want)
		}
	}
	for _, event := range slices.Concat(copySharedRowEvents, []string{"ask.opened", "comment.delivery", "message.created", "thread.follower_added"}) {
		if !holders[event] {
			t.Errorf("no session stands in the sample of %s, want one: the events read are %v", event, types)
		}
	}
}

// TestAReplicasFollowersAreTheOnesThatItsEventsName lets one session follow a comment's thread and a question, and
// another follow and leave them. In each replica the row, the event that explains it and the graph name one session.
func TestAReplicasFollowersAreTheOnesThatItsEventsName(t *testing.T) {
	t.Parallel()
	c := copyCase{t, storetest.Open(t), copyOptions{CopyID: "followers", PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}}
	t.Run("follow", func(t *testing.T) {
		handler := newCopyTestServer(t, c.database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"OPEN","name":"Open"}`)
		copyTestPost(t, handler, "/api/v1/issues", `{"project":"OPEN","title":"A title","spec":"# Spec\n\nText.\n"}`)
		copyTestPost(t, handler, "/api/v1/issues/OPEN-1/comments", `{"body":"A thread."}`)
		copyTestPost(t, handler, "/api/v1/issues/OPEN-1/asks", `{"question":"Which one?","urgency":"low"}`)
		for _, item := range []string{"/api/v1/comments/" + c.read(`select id::text from comments`), "/api/v1/asks/" + c.read(`select id::text from asks`)} {
			for _, step := range [][2]string{{http.MethodPut, "stays"}, {http.MethodPut, "leaves"}, {http.MethodDelete, "leaves"}} {
				request := httptest.NewRequest(step[0], item+"/followers/session-that-"+step[1], nil)
				request.Header.Set("X-Dispatch-User", "alice")
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, request)
				if answer.Code != http.StatusNoContent {
					t.Fatalf("%s %s -> %d: %s", step[0], request.URL.Path, answer.Code, answer.Body)
				}
			}
		}
	})
	c.mustRun(3)

	for _, check := range []struct{ what, query, want string }{
		{"the sessions in the rows of the threads", `select string_agg(session_id || ' ' || follows, ', ' order by session_id) from comment_thread_follows`,
			"session-that-leaves false, session-that-leaves-r1 false, session-that-leaves-r2 false, session-that-stays true, session-that-stays-r1 true, session-that-stays-r2 true"},
		{"the sessions in the rows of the questions", `select string_agg(session_id, ', ' order by session_id) from ask_followers where session_id like 'session-that-%'`,
			"session-that-stays, session-that-stays-r1, session-that-stays-r2"},
		{"the rows of the threads that no event explains", `select coalesce(string_agg(f.session_id, ', ' order by f.session_id), 'none') from comment_thread_follows f
			where not exists (select from events e where e.type = case when f.follows then 'thread.follower_added' else 'thread.follower_removed' end
				and e.payload->>'comment_id' = f.comment_id::text and e.payload->>'session_id' = f.session_id
				and e.created_at between f.since - interval '1 minute' and f.since + interval '1 minute')`, "none"},
		{"the rows of the questions that no event explains", `select coalesce(string_agg(f.session_id, ', ' order by f.session_id), 'none') from ask_followers f
			where f.session_id like 'session-that-%' and not exists (select from events e where e.type = 'ask.follower_added'
				and e.payload->>'ask_id' = f.ask_id::text and e.payload->>'session_id' = f.session_id)`, "none"},
		{"the follower events of the questions, and those whose fact names their session", `select count(*) || ' ' || count(*) filter (where exists (
				select from graph_tuples g where g.source_event = e.id and g.kind = '` + graphstore.TupleFollowedBy + `' and g.to_kind = '` + graphstore.KindSession + `' and g.to_id = e.payload->>'session_id'))
			from events e where e.type in ('ask.follower_added', 'ask.follower_removed') and e.payload->>'session_id' like 'session-that-%'`, "9 9"},
	} {
		if got := c.read(check.query); got != check.want {
			t.Errorf("after the copy, %s: %q, want %q", check.what, got, check.want)
		}
	}
}
