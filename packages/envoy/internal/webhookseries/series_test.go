package webhookseries

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
)

// largeItems is a JSON array of about size bytes of objects, each holding a nested action when
// nested is set, for the rows that read a body of several MiB.
func largeItems(size int, nested bool) string {
	item := `{"number":1,"labels":[{"name":"bug"},{"name":"p0"}],"title":"an item with \"quotes\" and [brackets] {braces}"}`
	if nested {
		item = `{"number":1,"action":"closed","labels":[{"name":"bug"}],"title":"an item with \"action\": \"opened\""}`
	}
	return "[" + strings.Repeat(item+",", size/(len(item)+1)) + "{}]"
}

// BodyAction reads a GitHub body's action from its first top-level member named action when it
// is a string, through the action list of the delivery's event. The scan stops at that member: a
// body that breaks after it keeps its action, and a body that reaches its end, or breaks, before
// any such member takes none: a value nested past maxDepth levels before it is malformed to the
// scan, which skips nested values in one loop with no recursion. Each row's label is derived by
// hand. Where the body is valid JSON, names action once at its top level and nests no deeper than
// maxDepth before it, the label is the listener's (ActionOf of the decoded payload); a body
// malformed after its action keeps that action here, where the listener's decode fails and it
// answers 400 with none.
func TestTheBodyActionIsTheFirstTopLevelActionTheScanReaches(t *testing.T) {
	t.Parallel()
	items, nested := largeItems(4<<20, false), largeItems(4<<20, true)
	deep := strings.Repeat("[", maxDepth+1) + strings.Repeat("]", maxDepth+1)
	deepest := strings.Repeat("[", maxDepth) + strings.Repeat("]", maxDepth)
	for _, row := range []struct {
		name, event, body, want string
	}{
		{"first member", "issues", `{"action":"opened","number":1}`, "opened"},
		{"later member", "issues", `{"number":1,"issue":{"action":"closed"},"action":"opened"}`, "opened"},
		{"white space", "issues", " \n{ \"action\" :\t\"opened\" } \r\n", "opened"},
		{"repeated, the first counts", "issues", `{"action":"opened","action":"closed"}`, "opened"},
		{"repeated, the first is no string", "issues", `{"action":7,"action":"opened"}`, "none"},
		{"null", "issues", `{"action":null}`, "none"},
		{"an empty string", "issues", `{"action":""}`, "none"},
		{"wrong case", "issues", `{"Action":"opened"}`, "none"},
		{"escaped name", "issues", `{"\u0061ction":"opened"}`, "opened"},
		{"escaped value", "issues", `{"action":"op\u0065ned"}`, "opened"},
		{"nested only", "issues", `{"pull_request":{"action":"closed"},"list":[{"action":"opened"}],"text":"\"action\":\"opened\""}`, "none"},
		{"nested past the depth limit before the action", "issues", `{"list":` + deep + `,"action":"opened"}`, "none"},
		{"nested to the depth limit before the action", "issues", `{"list":` + deepest + `,"action":"opened"}`, "opened"},
		{"no action", "push", `{"ref":"refs/heads/main","forced":false,"size":3}`, "none"},
		{"outside the event's list", "issues", `{"action":"frobbed"}`, "other"},
		{"an event with no action", "push", `{"action":"opened"}`, "other"},
		{"an event outside the list", "sponsorship", `{"action":"created"}`, "other"},
		{"workflow_job's queued", "workflow_job", `{"action":"queued"}`, "queued"},
		{"no JSON", "issues", `action=opened`, "none"},
		{"cut short inside the action", "issues", `{"action":"ope`, "none"},
		{"broken before the action", "issues", `{"number":1,,"action":"opened"}`, "none"},
		{"brackets unclosed in order before the action", "issues", `{"list":[1,2},"action":"opened"}`, "none"},
		{"an unended string before the action", "issues", `{"title":"no end,"action":"opened"}`, "none"},
		{"broken after the action", "issues", `{"action":"opened",,}`, "opened"},
		{"cut short after the action", "issues", `{"action":"opened","pull_request":{"number":`, "opened"},
		{"an array", "issues", `["action","opened"]`, "none"},
		{"a string", "issues", `"action"`, "none"},
		{"top-level null", "issues", `null`, "none"},
		{"empty", "issues", ``, "none"},
		{"4 MiB, the action first", "issues", `{"action":"opened","items":` + nested + `}`, "opened"},
		{"4 MiB, the action last", "issues", `{"items":` + nested + `,"action":"labeled"}`, "labeled"},
		{"4 MiB, nested actions only", "issues", `{"items":` + nested + `}`, "none"},
		{"4 MiB, no action", "issues", `{"items":` + items + `}`, "none"},
		{"4 MiB, cut short before the action", "issues", `{"items":` + items[:len(items)-2], "none"},
		{"4 MiB, broken before the action", "issues", `{"items":` + items + `],"action":"opened"}`, "none"},
		{"4 MiB, broken after the action", "issues", `{"action":"opened","items":` + items[:len(items)/2], "opened"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := BodyAction(row.event, []byte(row.body)); got != row.want {
				t.Errorf("BodyAction(%q, %.80s… of %d bytes) = %q; want %q", row.event, row.body, len(row.body), got, row.want)
			}
			var payload map[string]any
			decoded := json.Unmarshal([]byte(row.body), &payload) == nil
			switch {
			case strings.HasPrefix(row.name, "repeated"), strings.Contains(row.name, "past the depth limit"):
			case decoded && ActionOf(row.event, payload) != row.want:
				t.Errorf("the listener reads %q from the valid body; the scan %q", ActionOf(row.event, payload), row.want)
			case strings.Contains(row.name, "after the action") && decoded:
				t.Errorf("the body broken after its action decodes, so it shows no body the listener answers 400")
			}
		})
	}
}

// The scan allocates the action's value alone: skipping 4 MiB of members before the action, or a
// whole body with no action, allocates no more than reading the same action from a body of a few
// bytes, and the walk of a body with no action allocates nothing.
func TestTheBodyActionScanAllocatesTheActionAlone(t *testing.T) {
	// Not parallel: testing.AllocsPerRun refuses a parallel test.
	items := largeItems(4<<20, true)
	small := []byte(`{"action":"labeled"}`)
	last := []byte(`{"items":` + items + `,"action":"labeled"}`)
	absent := []byte(`{"items":` + items + `}`)
	read := func(body []byte) float64 {
		return testing.AllocsPerRun(5, func() { BodyAction("issues", body) })
	}
	if alone, past := read(small), read(last); past != alone {
		t.Errorf("reading the action after 4 MiB allocates %v times a read; from a body of %d bytes, %v", past, len(small), alone)
	}
	if walk := read(absent); walk != 0 {
		t.Errorf("the walk of 4 MiB with no top-level action allocates %v times a read; want 0", walk)
	}
}

// SlackKind reads a Slack body's kind by the listener's rule (contracts.SlackKind) from the first
// top-level member named event when it is an object and the first member named type within it:
// mention for app_mention, and message for every other body, one the scan cannot read up to that
// type included.
func TestTheSlackKindIsReadFromTheFirstEventsType(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body, want string
	}{
		{"a mention", `{"type":"event_callback","event_id":"Ev1","event":{"type":"app_mention","text":"hi"}}`, "mention"},
		{"a message", `{"type":"event_callback","event":{"type":"message","text":"app_mention"}}`, "message"},
		{"url_verification", `{"type":"url_verification","challenge":"c"}`, "message"},
		{"escaped type", `{"event":{"t\u0079pe":"app_mention"}}`, "mention"},
		{"type repeated, the first counts", `{"event":{"type":"app_mention","type":"message"}}`, "mention"},
		{"event repeated, the first counts", `{"event":{"type":"message"},"event":{"type":"app_mention"}}`, "message"},
		{"wrong case", `{"event":{"Type":"app_mention"}}`, "message"},
		{"an event that is no object", `{"event":"app_mention"}`, "message"},
		{"a type that is no string", `{"event":{"type":["app_mention"]}}`, "message"},
		{"top-level type only", `{"type":"app_mention"}`, "message"},
		{"cut short inside the event", `{"event":{"type":"app_mention"`, "message"},
		{"broken after the event", `{"event":{"type":"app_mention"},,`, "mention"},
		{"no JSON", `type=app_mention`, "message"},
		{"top-level null", `null`, "message"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := SlackKind([]byte(row.body)); got != row.want {
				t.Errorf("SlackKind(%s) = %q; want %q", row.body, got, row.want)
			}
		})
	}
}

// Each program counts in its own result list: a result outside it counts as other, and a tuple
// serves each listed result, other among them, at 0 until counted.
func TestADeliveryCountsUnderItsProgramsResultList(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	deliveries := NewDeliveries(met, "stored", "duplicate", "refused", "ignored")
	deliveries.Count(RouteGitHub, "issues", "opened", "530187643", "stored", 300)
	deliveries.Count(RouteGitHub, "issues", "opened", "530187643", "published", 200)
	answer := httptest.NewRecorder()
	met.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := answer.Body.String()
	for _, want := range []string{
		`envoy_webhook_deliveries_total{route="github",event="issues",hook="530187643",action="opened",result="stored"} 1`,
		`envoy_webhook_deliveries_total{route="github",event="issues",hook="530187643",action="opened",result="other"} 1`,
		`envoy_webhook_deliveries_total{route="github",event="issues",hook="530187643",action="opened",result="duplicate"} 0`,
		`envoy_webhook_deliveries_total{route="github",event="issues",hook="530187643",action="opened",result="ignored"} 0`,
		`envoy_webhook_body_bytes_count{route="github"} 2`,
		`envoy_webhook_body_bytes_sum{route="github"} 500`,
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("the scrape writes no %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, `result="published"`) {
		t.Errorf("the scrape writes a result outside the program's list:\n%s", body)
	}
}
