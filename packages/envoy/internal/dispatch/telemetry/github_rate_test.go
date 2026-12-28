package telemetry_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/testnatsstream"
)

var githubRateCase = filepath.Join("testdata", "one-record", "github-rate")

const createGithubRateView = "CREATE MATERIALIZED VIEW events.github_rate_mv TO events.github_rate DEFINER = CURRENT_USER SQL SECURITY DEFINER AS "

func githubRateDuplicateAndRetiredSubject(t *testing.T, store *telemetrytest.Store) {
	loaded, err := telemetrytest.LoadCase(githubRateCase)
	if err != nil {
		t.Fatal(err)
	}
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), "SYSTEM STOP MERGES events.github_rate"); err != nil {
		t.Fatal(err)
	}
	build := func(publish telemetrytest.Publish) (subject string, data []byte, id string) {
		t.Helper()
		messages, err := publish.Messages()
		if err != nil || len(messages) != 1 {
			t.Fatalf("%s makes %d messages, %v; want one", publish.Path, len(messages), err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(messages[0].Data, &item); err != nil {
			t.Fatal(err)
		}
		return messages[0].Subject, messages[0].Data, item.SourceEventID
	}
	info, err := store.JS.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	window := info.Config.Duplicates
	subject, first, id := build(loaded.Publishes[0])
	const lane = "notifications.envoy.github_rate."
	if !strings.HasPrefix(subject, lane) {
		t.Fatalf("the case's first message is on %s, want the notification stream's lane %s>", subject, lane)
	}
	for i, want := range []bool{false, true} {
		ack, err := store.JS.Publish(subject, first, nats.MsgId(id))
		if err != nil {
			t.Fatalf("publish %d of %s: %v", i+1, id, err)
		}
		if ack.Stream != testnatsstream.NotificationsStream || ack.Duplicate != want {
			t.Fatalf("publish %d of %s at once was answered by %s, duplicate %t; want %s, duplicate %t", i+1, id, ack.Stream, ack.Duplicate, testnatsstream.NotificationsStream, want)
		}
	}
	t.Logf("%s: published on %s, and again at once, which the stream's %s duplicate window dropped", id, subject, window)
	store.Settle(t)
	againSubject, again, againID := build(loaded.Publishes[0])
	if againSubject != subject || againID != id || string(again) == string(first) {
		t.Fatalf("the message built again is on %s under %s, the same bytes %t; want the same subject and id, and a new envelope", againSubject, againID, string(again) == string(first))
	}
	if _, err := store.JS.Publish(subject, again); err != nil {
		t.Fatal(err)
	}
	retiredSubject := "notifications.ci." + strings.TrimPrefix(subject, lane) + ".github_rate"
	_, retired, retiredID := build(loaded.Publishes[1])
	ack, err := store.JS.Publish(retiredSubject, retired, nats.MsgId(retiredID))
	if err != nil {
		t.Fatal(err)
	}
	if ack.Stream != testnatsstream.CIStream {
		t.Fatalf("the publish on the retired subject %s was stored on %s, want %s", retiredSubject, ack.Stream, testnatsstream.CIStream)
	}
	store.Settle(t)
	stream, err := store.JS.StreamInfo(testnatsstream.NotificationsStream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatal(err)
	}
	if stored := stream.State.Subjects[subject]; stored != 2 {
		t.Errorf("the stream holds %d messages on %s, want the first publish and the copy", stored, subject)
	}
	quoted := "'" + id + "'"
	if copies := count(t, store, "SELECT count() FROM events.bus WHERE stream = 'ENVOY_NOTIFICATIONS' AND subject = '"+subject+"' AND JSONExtractString(body, 'source_event_id') = "+quoted); copies != 2 {
		t.Errorf("events.bus holds %d copies of %s, want 2", copies, id)
	}
	if rows := count(t, store, "SELECT count() FROM events.github_rate FINAL WHERE message_id = "+quoted); rows != 1 {
		t.Errorf("events.github_rate holds %d rows FINAL of %s, want 1", rows, id)
	}
	if rows := count(t, store, "SELECT count() FROM events.github_rate WHERE message_id = "+quoted); rows != 2 {
		t.Errorf("control: events.github_rate holds %d rows of %s with merges stopped, want one for each of the 2 copies, so FINAL's one row is the key's doing", rows, id)
	}
	retiredQuoted := "'" + retiredID + "'"
	if copies := count(t, store, "SELECT count() FROM events.bus WHERE stream = 'ENVOY_CI_EVENTS' AND subject = '"+retiredSubject+"' AND JSONExtractString(body, 'source_event_id') = "+retiredQuoted); copies != 1 {
		t.Fatalf("events.bus holds %d copies of %s on the retired subject %s, want 1", copies, retiredID, retiredSubject)
	}
	if rows := count(t, store, "SELECT count() FROM events.github_rate WHERE message_id = "+retiredQuoted); rows != 0 {
		t.Errorf("events.github_rate holds %d rows of %s, the message on the retired subject %s, want none", rows, retiredID, retiredSubject)
	}
	t.Logf("%s: on the retired subject %s, a row of events.bus and none of events.github_rate", retiredID, retiredSubject)

	query := store.Query(t, telemetrytest.Admin, "SELECT as_select FROM system.tables WHERE database = 'events' AND name = 'github_rate_mv'")
	query = strings.NewReplacer(`\n`, "\n", `\'`, "'", `\\`, `\`).Replace(query)
	retiredRule := strings.NewReplacer("'ENVOY_NOTIFICATIONS'", "'ENVOY_CI_EVENTS'", "'"+lane+"'", "'notifications.ci.'")
	for _, rule := range []string{"'ENVOY_NOTIFICATIONS'", "'" + lane + "'"} {
		if n := strings.Count(query, rule); n != 1 {
			t.Fatalf("control: the view's query holds %s %d times, want once:\n%s", rule, n, query)
		}
	}
	defer putGithubRateViewBack(t, store, query)
	for _, statement := range []string{"DROP VIEW events.github_rate_mv SYNC", createGithubRateView + retiredRule.Replace(query)} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("control: %s: %v", statement, err)
		}
	}
	row, err := json.Marshal(map[string]string{"stream": testnatsstream.CIStream, "subject": retiredSubject, "body": string(retired)})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Client(telemetrytest.Connect).Exec(t.Context(), "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+string(row)); err != nil {
		t.Fatalf("control: insert the retired message as the reader: %v", err)
	}
	if rows := count(t, store, "SELECT count() FROM events.github_rate WHERE message_id = "+retiredQuoted); rows != 1 {
		t.Errorf("control: the view set to the retired lane makes %d rows of %s, want 1, so the check could fail", rows, retiredID)
	} else {
		t.Logf("control: the view set to the retired lane makes a row of %s", retiredID)
	}
	if err := admin.Exec(t.Context(), "SYSTEM START MERGES events.github_rate"); err != nil {
		t.Fatalf("start the merges of events.github_rate: %v", err)
	}
}

func putGithubRateViewBack(t *testing.T, store *telemetrytest.Store, query string) {
	t.Helper()
	schema := store.Client(telemetrytest.Schema)
	for _, statement := range []string{"DROP VIEW IF EXISTS events.github_rate_mv SYNC", createGithubRateView + query} {
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Errorf("put events.github_rate_mv back: %s: %v", statement, err)
		}
	}
}

const githubRateTimeRule = `'^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,9})?Z$'`

func TestAGithubRateFieldOutOfItsContractMakesTheRowMalformed(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.KeepSchema = true
	store := migratedStoreWith(t, options)
	loaded, err := telemetrytest.LoadCase(githubRateCase)
	if err != nil {
		t.Fatal(err)
	}
	const inForm = "2026-12-18 10:00:30.000000000"
	set := func(key string, value any) func(map[string]any) {
		return func(payload map[string]any) { payload[key] = value }
	}
	variants := []struct {
		seq            uint64
		change         func(payload map[string]any)
		source, id     string
		readAt, wanted string
	}{
		{1, set("previous_read_at", "2026-12-18T10:00:00Z"), "", "", inForm, "['previous_read_at']"},
		{11, set("read_at", "2026-12-18T10:00:30Z"), "", "", inForm, "[]"},
		{12, set("read_at", "2026-12-18T10:00:30.123456789Z"), "", "", "2026-12-18 10:00:30.123456789", "[]"},
		{13, set("read_at", "2026-12-18T10:00:30.1234567891Z"), "", "", `\N`, "['read_at']"},
		{14, set("read_at", "1797588030"), "", "", `\N`, "['read_at']"},
		{15, set("read_at", 1797588030), "", "", `\N`, "['read_at']"},
		{16, set("read_at", "2026-12-18T10:00:30+00:00"), "", "", `\N`, "['read_at']"},
		{17, set("read_at", "2026-12-18T11:00:30+01:00"), "", "", `\N`, "['read_at']"},
		{18, set("read_at", "2026-12-18 10:00:30"), "", "", `\N`, "['read_at']"},
		{19, set("read_at", ""), "", "", `\N`, "['read_at']"},
		{20, set("read_at", "2026-13-18T10:00:30Z"), "", "", `\N`, "['read_at']"},
		{21, set("previous_read_at", nil), "", "", inForm, "['previous_read_at']"},
		{22, func(payload map[string]any) { delete(payload, "leaving") }, "", "", inForm, "['leaving']"},
		{23, set("windows", []any{map[string]any{"resource": "core", "limit": 15000, "remaining": 14990, "used": 10, "reset": "1797590516"}}), "", "", inForm, "['windows.reset']"},
		{24, set("holds_set", []any{map[string]any{"hold_id": "installation:171974194@0", "scope_kind": "installation", "scope_id": "171974194",
			"stops": "all", "stops_name": "", "started_at": "2026-12-18T10:00:12Z", "cause": "primary_limit", "detail": ""}}), "", "", inForm, "['holds_set.until']"},
		{25, set("callers", []any{map[string]any{"caller": "api", "calls": []any{map[string]any{"resource": "core", "status_class": "200", "count": 1}}}}), "", "", inForm, "['callers.calls.status_class']"},
		{26, func(map[string]any) {}, "broker", "", inForm, "['source']"},
		{27, set("app_id", "5341305"), "", "", inForm, "['app_id']"},
		{28, set("windows", []any{map[string]any{"resource": "core", "limit": 15000, "remaining": "14990", "used": 10, "reset": "2026-12-18T10:41:56Z"}}), "", "", inForm, "['windows.remaining']"},
		{29, set("callers", []any{map[string]any{"caller": "api", "calls": []any{map[string]any{"resource": "core", "status_class": "2xx", "count": "1"}}}}), "", "", inForm, "['callers.calls.count']"},
		{30, set("holds_set", []any{map[string]any{"hold_id": "installation:171974194@1797588012000", "scope_kind": "installation", "scope_id": "171974194",
			"stops": "all", "stops_name": "", "started_at": "2026-12-18T10:00:12Z", "until": "2026-12-18T10:01:30Z", "cause": "primary_limit", "detail": map[string]any{"strikes": 3}}}), "", "", inForm, "['holds_set.detail']"},
		{31, set("callers", []any{map[string]any{"caller": "api", "calls": []any{map[string]any{"resource": "core", "status_class": "refused", "count": 2}}}}), "", "", inForm, "[]"},
		{32, func(map[string]any) {}, "", "github-rate.dispatch.wrong.32", inForm, "['message_id']"},
	}
	insert := "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"
	var want strings.Builder
	malformed := map[string]int{}
	for _, variant := range variants {
		var payload map[string]any
		if err := json.Unmarshal(loaded.Publishes[0].Payload, &payload); err != nil {
			t.Fatal(err)
		}
		payload["seq"] = variant.seq
		if variant.seq != 1 {
			payload["previous_read_at"] = "2026-12-18T10:00:00Z"
		}
		variant.change(payload)
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		messages, err := (telemetrytest.Publish{Route: "github-rate", Payload: data, Source: variant.source, ID: variant.id}).Messages()
		if err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(map[string]string{"stream": testnatsstream.NotificationsStream, "subject": messages[0].Subject, "body": string(messages[0].Data)})
		if err != nil {
			t.Fatal(err)
		}
		insert += string(row) + "\n"
		fmt.Fprintf(&want, "%d\t%s\t%s\n", variant.seq, variant.readAt, variant.wanted)
		if field := strings.Trim(variant.wanted, "[]'"); field != "" {
			malformed[field]++
		}
	}
	if err := store.Client(telemetrytest.Connect).Exec(t.Context(), insert); err != nil {
		t.Fatalf("insert the messages as the reader: %v", err)
	}
	const rows = "SELECT seq, read_at, malformed FROM events.github_rate FINAL ORDER BY seq"
	if got := store.Query(t, telemetrytest.DispatchReader, rows); got != strings.TrimSuffix(want.String(), "\n") {
		t.Errorf("events.github_rate holds (seq, read_at, malformed):\n%s\nwant:\n%s", got, want.String())
	}
	var counted strings.Builder
	for _, field := range slices.Sorted(maps.Keys(malformed)) {
		fmt.Fprintf(&counted, "%s\t%d\n", field, malformed[field])
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT field, sum(messages) FROM events.github_rate_malformed GROUP BY field ORDER BY field"); got != strings.TrimSuffix(counted.String(), "\n") {
		t.Errorf("legion_reader reads in events.github_rate_malformed (field, messages):\n%s\nwant:\n%s", got, counted.String())
	}
	const columns = "SELECT arrayStringConcat(groupArray(name), ',') FROM (SELECT name FROM system.columns WHERE database = 'events' AND table = 'github_rate_malformed' ORDER BY position)"
	const malformedColumns = "hour,program,deployment,field,messages"
	if got := store.Query(t, telemetrytest.Reader, columns); got != malformedColumns {
		t.Errorf("legion_reader reads events.github_rate_malformed's columns as %q, want %q", got, malformedColumns)
	}
	view := store.Query(t, telemetrytest.Admin, "SELECT as_select FROM system.tables WHERE database = 'events' AND name = 'github_rate_malformed'")
	view = strings.NewReplacer(`\n`, "\n", `\'`, "'", `\\`, `\`).Replace(view)
	const replace = "CREATE OR REPLACE VIEW events.github_rate_malformed DEFINER = CURRENT_USER SQL SECURITY DEFINER AS "
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), replace+"SELECT *, 'PRIV' AS project FROM ("+view+")"); err != nil {
		t.Fatalf("control: events.github_rate_malformed with a project column: %v", err)
	}
	if got := store.Query(t, telemetrytest.Reader, columns); got == malformedColumns {
		t.Errorf("control: events.github_rate_malformed with a project column still reads as %q, so the check cannot fail", got)
	} else {
		t.Logf("control: events.github_rate_malformed with a project column reads as %q", got)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), replace+view); err != nil {
		t.Fatalf("put events.github_rate_malformed back: %v", err)
	}

	admin := store.Client(telemetrytest.Admin)
	query := store.Query(t, telemetrytest.Admin, "SELECT as_select FROM system.tables WHERE database = 'events' AND name = 'github_rate_mv'")
	query = strings.NewReplacer(`\n`, "\n", `\'`, "'", `\\`, `\`).Replace(query)
	if n := strings.Count(query, githubRateTimeRule); n != 1 {
		t.Fatalf("control: the view's query holds the time rule %d times, want once:\n%s", n, query)
	}
	defer putGithubRateViewBack(t, store, query)
	for _, statement := range []string{
		"DROP VIEW events.github_rate_mv SYNC",
		createGithubRateView + strings.Replace(query, githubRateTimeRule, "'.*'", 1),
		"TRUNCATE TABLE events.github_rate SYNC",
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("control: %s: %v", statement, err)
		}
	}
	if err := store.Client(telemetrytest.Connect).Exec(t.Context(), insert); err != nil {
		t.Fatalf("control: insert the messages as the reader: %v", err)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT read_at, malformed FROM events.github_rate FINAL WHERE seq = 14"); got != inForm+"\t[]" {
		t.Errorf("control: the view read best effort stores the unix-seconds string as %q, want the time %s with nothing malformed, so the check could fail", got, inForm)
	} else {
		t.Logf("control: the view read best effort stores the unix-seconds string as the time %s and names nothing malformed", inForm)
	}
	for _, statement := range []string{"DROP VIEW events.github_rate_mv SYNC", createGithubRateView + query} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("put events.github_rate_mv back: %s: %v", statement, err)
		}
	}
}

func TestLegionReaderCountsNoMalformedGithubRateMessageOfAPrivateProject(t *testing.T) {
	store := migratedStore(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1}, {Project: "PV", Visibility: model.ProjectPrivate, EventID: 1},
	}); err != nil {
		t.Fatalf("mark PB public and PV private: %v", err)
	}
	loaded, err := telemetrytest.LoadCase(githubRateCase)
	if err != nil {
		t.Fatal(err)
	}
	var daemon json.RawMessage
	for _, publish := range loaded.Publishes {
		if strings.Contains(string(publish.Payload), `"program": "legion-daemon"`) || strings.Contains(string(publish.Payload), `"program":"legion-daemon"`) {
			daemon = publish.Payload
			break
		}
	}
	if daemon == nil {
		t.Fatal("the github-rate case holds no daemon message")
	}
	insert := "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"
	for _, project := range []string{"PB", "PV"} {
		var payload map[string]any
		if err := json.Unmarshal(daemon, &payload); err != nil {
			t.Fatal(err)
		}
		box := "box-" + strings.ToLower(project)
		payload["project"], payload["deployment"], payload["process"], payload["read_at"] = project, box, box+"/1", "1797588030"
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		messages, err := (telemetrytest.Publish{Route: "github-rate", Payload: data}).Messages()
		if err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(map[string]string{"stream": testnatsstream.NotificationsStream, "subject": messages[0].Subject, "body": string(messages[0].Data)})
		if err != nil {
			t.Fatal(err)
		}
		insert += string(row) + "\n"
	}
	if err := store.Client(telemetrytest.Connect).Exec(t.Context(), insert); err != nil {
		t.Fatalf("insert the messages as the reader: %v", err)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT deployment, malformed FROM events.github_rate FINAL ORDER BY deployment"); got != "box-pb\t['read_at']\nbox-pv\t['read_at']" {
		t.Fatalf("events.github_rate holds (deployment, malformed):\n%s\nwant box-pb's and box-pv's messages, each malformed on read_at", got)
	}
	const counts = "SELECT deployment, field, sum(messages) FROM events.github_rate_malformed GROUP BY deployment, field ORDER BY deployment"
	if got := store.Query(t, telemetrytest.Reader, counts); got != "box-pb\tread_at\t1" {
		t.Errorf("legion_reader reads in events.github_rate_malformed (deployment, field, messages):\n%s\nwant box-pb's message alone", got)
	}

	text, err := os.ReadFile(filepath.Join("schema", "20261219034609_github_rate.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	const head, rule = "CREATE VIEW IF NOT EXISTS events.github_rate_malformed", " AND (project_key = '' OR project_key IN (SELECT project_key FROM events.public_projects))"
	at := strings.Index(string(text), head)
	if at < 0 {
		t.Fatalf("the migration holds no %q", head)
	}
	view := string(text[at:])
	view = view[:strings.Index(view, ";\n")]
	if n := strings.Count(view, rule); n != 1 {
		t.Fatalf("control: the view's statement holds its project rule %d times, want once:\n%s", n, view)
	}
	ruleless := strings.Replace(strings.Replace(view, rule, "", 1), "CREATE VIEW IF NOT EXISTS", "CREATE OR REPLACE VIEW", 1)
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), ruleless); err != nil {
		t.Fatalf("control: the view with its project rule taken out: %v", err)
	}
	if got := store.Query(t, telemetrytest.Reader, counts); got != "box-pb\tread_at\t1\nbox-pv\tread_at\t1" {
		t.Errorf("control: the view with its project rule taken out shows legion_reader\n%s\nwant box-pv's message too, so the check could fail", got)
	} else {
		t.Logf("control: with its project rule taken out, events.github_rate_malformed shows legion_reader box-pv's message")
	}
}
