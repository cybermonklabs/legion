package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// rawRequestText and rawRequestJSON are one request's line in the two forms before redaction: a
// session's caller, a person's credential, the tailnet's host, two addresses and a key in its path.
const (
	rawRequestText = `time=2026-12-18T17:42:40.80290986Z level=INFO msg="dispatch: request" method=POST route=/api/v1/issues/{key}/comments path=/api/v1/issues/ACME-7/comments caller_kind=session caller=6f0c6b52-4c1d-4b47-9d43-2a7b3c9e1f10 host=dispatch.example.ts.net address=198.51.100.7 peer=10.1.2.3 user_agent="dispatch/21.41.1 (@sjawhar/pi-envoy)" status=201 elapsed_ms=387 bytes=651 db_ms=300 db_calls=40 db_wait_ms=0 roster_wait_ms=0 credential=token:alice@example.com`
	rawRequestJSON = `{"time":"2026-12-18T17:42:40.80290986Z","severity":"INFO","message":"dispatch: request","method":"POST","route":"/api/v1/issues/{key}/comments","path":"/api/v1/issues/ACME-7/comments","caller_kind":"session","caller":"6f0c6b52-4c1d-4b47-9d43-2a7b3c9e1f10","host":"dispatch.example.ts.net","address":"198.51.100.7","peer":"10.1.2.3","user_agent":"dispatch/21.41.1 (@sjawhar/pi-envoy)","status":201,"elapsed_ms":387,"bytes":651,"db_ms":300,"db_calls":40,"db_wait_ms":0,"roster_wait_ms":0,"credential":"token:alice@example.com"}`
)

// rawRequestPrivates are the values of rawRequestText that no redacted line may hold.
var rawRequestPrivates = []string{"ACME-7", "6f0c6b52", "ts.net", "198.51.100.7", "10.1.2.3", "alice@example.com"}

// lineValues is a line's fields by key.
func lineValues(t *testing.T, line string) map[string]lineField {
	t.Helper()
	fields, err := parseLineFields(line)
	if err != nil {
		t.Fatalf("%v: %s", err, line)
	}
	values := map[string]lineField{}
	for _, f := range fields {
		values[f.Key] = f
	}
	return values
}

// TestMixRedactsTheJSONForm: mix-redact gives a request line's JSON form the placeholders it gives
// the text form of the same request, member by member, its numbers left numbers; and mix-fetch's
// redaction reads the same request line from either form.
func TestMixRedactsTheJSONForm(t *testing.T) {
	page, err := json.Marshal([]loggingEntry{{TextPayload: rawRequestText}})
	if err != nil {
		t.Fatal(err)
	}
	redactedPage, err := mixRedact(page, false, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	var entries []loggingEntry
	if err := json.Unmarshal(redactedPage, &entries); err != nil {
		t.Fatal(err)
	}
	text := lineValues(t, entries[0].TextPayload)
	redactedLine, err := mixRedact([]byte(rawRequestJSON+"\n"), false, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	member := lineValues(t, string(redactedLine))
	for key, field := range text {
		if key == "msg" || key == "level" {
			continue
		}
		if member[key].Value != field.Value {
			t.Errorf("%s: the JSON form's %q, the text form's %q", key, member[key].Value, field.Value)
		}
	}
	for _, key := range []string{"status", "elapsed_ms", "bytes"} {
		if member[key].Kind != lineJSONValue {
			t.Errorf("the redacted JSON line's %s is no number: %s", key, redactedLine)
		}
	}
	for _, private := range rawRequestPrivates {
		if strings.Contains(string(redactedLine), private) {
			t.Errorf("the redacted JSON line holds %q: %s", private, redactedLine)
		}
	}

	fromText, err := mixLine(newRedactor(false), loggingEntry{TextPayload: rawRequestText})
	if err != nil {
		t.Fatal(err)
	}
	fromJSON, err := mixLine(newRedactor(false), loggingEntry{JSONPayload: json.RawMessage(rawRequestJSON)})
	if err != nil {
		t.Fatal(err)
	}
	if fromText != fromJSON {
		t.Errorf("mix-fetch read\n %+v\nfrom the JSON form and\n %+v\nfrom the text form", fromJSON, fromText)
	}
}

// TestMixRedactRedactsAJSONEntry: an entry of the JSON form keeps the placeholder project and only
// the namespace and container labels; a request line's members are redacted as the text form's
// fields are, and an entry of another message has every string but its message and time replaced;
// either way the member names, their order and their JSON types stay as captured.
func TestMixRedactRedactsAJSONEntry(t *testing.T) {
	resource := `"logName":"projects/acme-prod-7/logs/stderr","resource":{"type":"k8s_container","labels":{"project_id":"acme-prod-7","cluster_name":"acme-cluster","location":"us-central1","namespace_name":"dispatch","pod_name":"dispatch-5f7d-abcde","container_name":"envoy-dispatch"}},"labels":{"compute.googleapis.com/resource_name":"node-acme-1"},"severity":"INFO"`
	request := strings.Replace(rawRequestJSON, `"severity":"INFO",`, "", 1)
	other := `{"msg":"github_rate_reading","time":"2026-12-18T17:18:15.447849903Z","owner":"acme-org","installation_id":"12345678","core_used":1610,"before_reset":false,"permissions":{"checks":"write"},"names":["SECRET_NAME"]}`
	page := `[{` + resource + `,"jsonPayload":` + request + `,"timestamp":"2026-12-18T17:42:40.80290986Z"},{` + resource + `,"jsonPayload":` + other + `,"timestamp":"2026-12-18T17:18:15.447849903Z"}]`
	privates := append(slices.Clone(rawRequestPrivates), "acme-prod-7", "acme-cluster", "us-central1", "dispatch-5f7d-abcde", "node-acme-1", "acme-org", "12345678", "SECRET_NAME")
	for i, payload := range []string{request, other} {
		out, err := mixRedact([]byte(page), false, false, i)
		if err != nil {
			t.Fatal(err)
		}
		for _, private := range privates {
			if strings.Contains(string(out), private) {
				t.Errorf("entry %d: the fixture holds %q:\n%s", i, private, out)
			}
		}
		var entries []loggingEntry
		if err := json.Unmarshal(out, &entries); err != nil || len(entries) != 1 {
			t.Fatalf("entry %d: the fixture is no one-entry page (%v):\n%s", i, err, out)
		}
		e := entries[0]
		wantLabels := map[string]string{"namespace_name": "dispatch", "container_name": "envoy-dispatch", "project_id": redactProject}
		if e.LogName != "projects/"+redactProject+"/logs/stderr" || e.Resource == nil || !reflect.DeepEqual(e.Resource.Labels, wantLabels) || e.Severity != "INFO" {
			t.Errorf("entry %d: log %q, resource %+v, severity %q", i, e.LogName, e.Resource, e.Severity)
		}
		before, err := parseLineFields(payload)
		if err != nil {
			t.Fatal(err)
		}
		after, err := parseLineFields(string(e.JSONPayload))
		if err != nil {
			t.Fatal(err)
		}
		if len(after) != len(before) {
			t.Fatalf("entry %d: %d members after, %d before", i, len(after), len(before))
		}
		for j := range before {
			if after[j].Key != before[j].Key || after[j].Kind != before[j].Kind || before[j].Kind == lineJSONValue && after[j].Value[:1] != before[j].Value[:1] {
				t.Errorf("entry %d: member %d is %+v, was %+v", i, j, after[j], before[j])
			}
		}
	}
	out, _ := mixRedact([]byte(page), false, false, 0)
	if member := lineValues(t, string(mustEntry(t, out).JSONPayload)); member["host"].Value != "dispatch.example.internal" || member["path"].Value != "/api/v1/issues/FIXT-1/comments" {
		t.Errorf("the request line's host %q and path %q, want the tailnet's placeholder and FIXT-1", member["host"].Value, member["path"].Value)
	}
	out, _ = mixRedact([]byte(page), false, false, 1)
	member := lineValues(t, string(mustEntry(t, out).JSONPayload))
	for key, want := range map[string]string{
		"msg": "github_rate_reading", "time": "2026-12-18T17:18:15.447849903Z", "owner": "owner-redacted", "core_used": "1610",
		"before_reset": "false", "permissions": `{"checks":"checks-redacted"}`, "names": `["names-redacted"]`,
	} {
		if member[key].Value != want {
			t.Errorf("the other entry's %s is %q, want %q", key, member[key].Value, want)
		}
	}
}

func mustEntry(t *testing.T, page []byte) loggingEntry {
	t.Helper()
	var entries []loggingEntry
	if err := json.Unmarshal(page, &entries); err != nil || len(entries) != 1 {
		t.Fatalf("no one-entry page (%v): %s", err, page)
	}
	return entries[0]
}

// TestMixWrapPutsTheLineInTheEnvelope: the Cloud Logging form's jsonPayload is the line less its
// severity, its severity and timestamp are the line's, its resource and log name the envelope's, and
// each committed form is mix-wrap's output of its committed line; a line with no severity, a line
// that is not of the JSON form and an envelope of two entries are refused.
func TestMixWrapPutsTheLineInTheEnvelope(t *testing.T) {
	dir := filepath.Join("testdata", "requestlines", "json")
	envelope, err := os.ReadFile(filepath.Join(dir, "envelope-dispatch-rate-reading.json"))
	if err != nil {
		t.Fatal(err)
	}
	env := mustEntry(t, envelope)
	for _, name := range mixTestFixtures {
		line, err := os.ReadFile(filepath.Join(dir, name+".line.json"))
		if err != nil {
			t.Fatal(err)
		}
		wrapped, err := mixWrap(envelope, line)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		committed, err := os.ReadFile(filepath.Join(dir, name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(wrapped, committed) {
			t.Errorf("%s.json is not mix-wrap's output of %s.line.json:\n%s", name, name, wrapped)
		}
		e := mustEntry(t, wrapped)
		lineFields, err := parseLineFields(string(line))
		if err != nil {
			t.Fatal(err)
		}
		values := lineValues(t, string(line))
		want := slices.DeleteFunc(slices.Clone(lineFields), func(f lineField) bool { return f.Key == "severity" })
		payload, err := parseLineFields(string(e.JSONPayload))
		if err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.RFC3339Nano, values["time"].Value)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case !slices.Equal(payload, want):
			t.Errorf("%s: jsonPayload\n %+v\nwant the line less its severity\n %+v", name, payload, want)
		case e.Severity != values["severity"].Value || !e.Timestamp.Equal(at):
			t.Errorf("%s: severity %q at %s, want the line's %q at %s", name, e.Severity, e.Timestamp, values["severity"].Value, at)
		case e.LogName != env.LogName || !reflect.DeepEqual(e.Resource, env.Resource):
			t.Errorf("%s: log %q and resource %+v, want the envelope's", name, e.LogName, e.Resource)
		case e.InsertID != "" || e.ReceiveTimestamp != "":
			t.Errorf("%s: the form keeps the envelope's insertId %q or receiveTimestamp %q", name, e.InsertID, e.ReceiveTimestamp)
		}
	}
	line := []byte(jsonFixtureLine(t, "issue-read"))
	for what, c := range map[string]struct {
		envelope, line []byte
		refusal        string
	}{
		"a line with no severity":        {envelope, []byte(`{"time":"2026-12-18T17:42:11Z","message":"dispatch: request"}`), "no severity"},
		"a line of the text form":        {envelope, []byte(rawRequestText), "not one line of the JSON form"},
		"an envelope of two entries":     {[]byte(`[{},{}]`), line, "2 entries"},
		"a line with no time":            {envelope, []byte(`{"severity":"INFO","message":"dispatch: request"}`), "time"},
		"two lines in place of one line": {envelope, append(append(slices.Clone(line), '\n'), line...), "not one line"},
	} {
		if _, err := mixWrap(c.envelope, c.line); err == nil || !strings.Contains(err.Error(), c.refusal) {
			t.Errorf("%s: mix-wrap answered %v, want a refusal naming %q", what, err, c.refusal)
		}
	}
}

// TestRedactHostHidesABracketedIPv6Address: a bracketed IPv6 Host is split on its port boundary, not
// its first colon, so no part of the address survives in the fixture. Seen failing first: the host
// was cut at its first colon, so the rest of the address, its brackets and its port stayed in the
// redacted value.
func TestRedactHostHidesABracketedIPv6Address(t *testing.T) {
	r := newRedactor(true)
	got := r.host("[2001:db8::1]:8080")
	if strings.Contains(got, "2001") || strings.Contains(got, "db8") || strings.Contains(got, "::") {
		t.Errorf("redacted host %q still holds part of the IPv6 address", got)
	}
	if !strings.HasSuffix(got, ":8080") {
		t.Errorf("redacted host %q dropped or mangled the port", got)
	}
}
