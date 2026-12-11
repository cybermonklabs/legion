package main

//ci:reads packages/envoy/scripts/fixtures/slack/** TestTheSlackPayloadUsesTheListenersKind loads Slack's published body through loadPayload

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	noActionRead   = "testdata/prometheus/no-action-label.json"
	withActionRead = "testdata/prometheus/with-action-label.json"
)

func (m *mixFile) route(name string) mixRoute {
	for _, r := range m.Routes {
		if r.Route == name {
			return r
		}
	}
	return mixRoute{}
}

// Fractional counts at different magnitudes expose order-dependent floating-point sums.
// Rebuilding one read must preserve every byte, including shares and original-count prose.
func TestTheSameFractionalReadingGivesTheSameMix(t *testing.T) {
	t.Parallel()
	rows := []struct {
		event, action, count string
	}{
		{"push", "none", "4503599627370496"},
		{"check_run", "created", "0.5"},
		{"check_run", "completed", "0.5"},
		{"issues", "other", "4503599627370496"},
		{"security_and_analysis", "none", "1"},
		{"issues", "status_changed", "1"},
	}
	var samples []any
	for _, row := range rows {
		samples = append(samples, map[string]any{
			"metric": map[string]string{"route": "github", "event": row.event, "action": row.action, "hook": "1"},
			"value":  []any{1796601600, row.count},
		})
	}
	for _, le := range []string{"1024", "+Inf"} {
		samples = append(samples, map[string]any{
			"metric": map[string]string{"route": "github", "le": le},
			"value":  []any{1796601600, "9007199254740996"},
		})
	}
	read, err := json.Marshal(map[string]any{
		"status": "success",
		"data":   map[string]any{"resultType": "vector", "result": samples},
	})
	if err != nil {
		t.Fatal(err)
	}
	var first []byte
	for i := range 128 {
		mix, err := buildMix(read, "fractional.json", "one fractional read")
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := encodeMix(mix)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = encoded
		} else if !bytes.Equal(first, encoded) {
			t.Fatalf("build %d differs from the first build of the same read:\nfirst:\n%s\ncurrent:\n%s", i+1, first, encoded)
		}
	}
}

// A listener's delivery series must all carry action, even events with no action in their
// payload. The same read with action labels added builds without changing its route buckets.
func TestTheMixBuilderRefusesAReadWithNoActionLabel(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "mix.json")
	var stdout, stderr bytes.Buffer
	code := run([]string{"mix", "-read", noActionRead, "-reading", "a test read", "-out", out}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), `no "action" label`) || !strings.Contains(stderr.String(), `event="check_run"`) {
		t.Errorf("exit %d, want 1 and a refusal naming the action label and a series without it; stderr:\n%s", code, stderr.String())
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("a refused read wrote %s (stat: %v)", out, err)
	}

	b, err := os.ReadFile(noActionRead)
	if err != nil {
		t.Fatal(err)
	}
	var read promAnswer
	if err := json.Unmarshal(b, &read); err != nil {
		t.Fatal(err)
	}
	actions := map[string]string{
		"check_run":             "completed",
		"check_suite":           "completed",
		"workflow_run":          "in_progress",
		"pull_request":          "edited",
		"push":                  "none",
		"issues":                "other",
		"security_and_analysis": "none",
		"message":               "none",
		"mention":               "none",
	}
	for _, sample := range read.Data.Result {
		if _, isBucket := sample.Metric["le"]; isBucket {
			continue
		}
		action, ok := actions[sample.Metric["event"]]
		if !ok {
			t.Fatalf("no control action for series %s", seriesText(sample.Metric))
		}
		sample.Metric["action"] = action
	}
	labelled, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	readPath := filepath.Join(t.TempDir(), "read.json")
	if err := os.WriteFile(readPath, labelled, 0o600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := run([]string{"mix", "-read", readPath, "-reading", "a test read", "-out", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("the labelled read: exit %d: %s", code, stderr.String())
	}
	mix, err := readMix(out)
	if err != nil {
		t.Fatal(err)
	}
	if mix.Provisional || mix.Reading != "a test read" {
		t.Errorf("the built mix is provisional %v and names the reading %q", mix.Provisional, mix.Reading)
	}
	total := 7800.0 + 700 + 120 + 60 + 80 + 3 + 7
	want := map[pairKey]float64{
		{"github", "check_run", "completed"}:      7800 / total,
		{"github", "check_suite", "completed"}:    700 / total,
		{"github", "workflow_run", "in_progress"}: 120 / total,
		{"github", "pull_request", "edited"}:      60 / total,
		{"github", "push", "none"}:                80 / total,
		{"slack", "message", "none"}:              3 / total,
		{"slack", "mention", "none"}:              7 / total,
	}
	if len(mix.Pairs) != len(want) {
		t.Errorf("the mix holds %d pairs, want %d", len(mix.Pairs), len(want))
	}
	for _, p := range mix.Pairs {
		key := pairKey{p.Route, p.Event, p.Action}
		if share, ok := want[key]; !ok || math.Abs(p.Share-share) > 1e-9 {
			t.Errorf("%s: share %v, want %v (present %v)", key, p.Share, share, ok)
		}
	}
	github := mix.route("github").BodyBytes
	if len(github) < 3 {
		t.Fatalf("github's histogram: %+v, want the read's finite buckets", github)
	}
	if got, want := github[2], (bucket{LE: 16384, Share: 5670.0 / 8790}); got.LE != want.LE || math.Abs(got.Share-want.Share) > 1e-9 {
		t.Errorf("github's third bucket %+v, want %+v", got, want)
	}
}

// Exclusions keep their original-read shares while retained pairs normalize separately.
// Histograms include every delivery, even excluded pairs, and hooks collapse into one pair.
// Schema lookup uses the complete pinned inventory, not just vendored derivation schemas.
func TestTheMixBuilderExcludesPairsWithoutUsablePayloads(t *testing.T) {
	t.Parallel()
	rows := []struct {
		route, event, action, hook string
		count                      string
	}{
		{"github", "check_run", "completed", "1", "40.5"},
		{"github", "check_run", "completed", "2", "19.5"},
		{"github", "workflow_job", "completed", "2", "30"},
		{"github", "push", "none", "3", "10"},
		{"github", "issues", "other", "3", "20"},
		{"github", "issues", "other", "4", "30"},
		{"github", "security_and_analysis", "none", "3", "25"},
		{"github", "check_run", "requested_action", "1", "0"},
		{"github", "check_run", "other", "1", "0"},
		{"github", "check_run", "none", "1", "0"},
		{"slack", "message", "none", "none", "10"},
		{"slack", "mention", "none", "none", "15"},
		{"slack", "unknown", "none", "none", "5"},
	}
	var samples []any
	for _, row := range rows {
		samples = append(samples, map[string]any{
			"metric": map[string]string{"route": row.route, "event": row.event, "action": row.action, "hook": row.hook},
			"value":  []any{1796601600, row.count},
		})
	}
	bounds := []string{"1024.0", "4096.0", "16384.0", "65536.0", "262144.0", "1048576.0", "4194304.0", "16777216.0", "+Inf"}
	for route, counts := range map[string][]int{
		"github": {40, 100, 170, 174, 174, 174, 174, 174, 175},
		"slack":  {5, 20, 30, 30, 30, 30, 30, 30, 30},
	} {
		for i, bound := range bounds {
			samples = append(samples, map[string]any{
				"metric": map[string]string{"route": route, "le": bound},
				"value":  []any{1796601600, fmt.Sprint(counts[i])},
			})
		}
	}
	answer := map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": samples}}
	read, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	mix, err := buildMix(read, "synthetic-coverage.json", "a hand-written exclusion test read")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := encodeMix(mix)
	if err != nil {
		t.Fatal(err)
	}
	mix, err = parseMix(encoded)
	if err != nil {
		t.Fatal(err)
	}
	wantExcluded := map[pairKey]excludedPair{
		{"github", "issues", "other"}: {
			Share: 50.0 / 205, Reason: "outside the listener's action list",
		},
		{"github", "security_and_analysis", "none"}: {
			Share: 25.0 / 205, Reason: "no schema at octokit/webhooks " + octokitCommit,
		},
		{"slack", "unknown", "none"}: {
			Share: 5.0 / 205, Reason: "no generator body of Slack kind unknown",
		},
	}
	if len(mix.Excluded) != len(wantExcluded) {
		t.Fatalf("excluded pairs: %+v, want other-action, schema-less and unknown Slack kind", mix.Excluded)
	}
	for _, got := range mix.Excluded {
		key := pairKey{got.Route, got.Event, got.Action}
		want, ok := wantExcluded[key]
		if !ok || math.Abs(got.Share-want.Share) > 1e-12 || got.Reason != want.Reason {
			t.Errorf("excluded %+v, want original share %g and reason %q (present %v)", got, want.Share, want.Reason, ok)
		}
	}
	wantPairs := map[pairKey]float64{
		{"github", "check_run", "completed"}:    60.0 / 125,
		{"github", "workflow_job", "completed"}: 30.0 / 125,
		{"github", "push", "none"}:              10.0 / 125,
		{"slack", "message", "none"}:            10.0 / 125,
		{"slack", "mention", "none"}:            15.0 / 125,
	}
	if len(mix.Pairs) != len(wantPairs) {
		t.Fatalf("retained pairs: %+v, want %+v", mix.Pairs, wantPairs)
	}
	for _, pair := range mix.Pairs {
		key := pairKey{pair.Route, pair.Event, pair.Action}
		want, exists := wantPairs[key]
		if !exists || math.Abs(pair.Share-want) > 1e-12 {
			t.Errorf("retained %s: share %g, want %g (present %v)", key, pair.Share, want, exists)
		}
	}
	wantRoutes := map[string][]bucket{
		"github": {{1024, 40.0 / 175}, {4096, 100.0 / 175}, {16384, 170.0 / 175}, {65536, 174.0 / 175}, {262144, 174.0 / 175}, {1048576, 174.0 / 175}, {4194304, 174.0 / 175}, {16777216, 1}},
		"slack":  {{1024, 5.0 / 30}, {4096, 20.0 / 30}, {16384, 1}, {65536, 1}, {262144, 1}, {1048576, 1}, {4194304, 1}, {16777216, 1}},
	}
	if len(mix.Routes) != len(wantRoutes) {
		t.Fatalf("routes: %+v, want github and slack", mix.Routes)
	}
	for _, route := range mix.Routes {
		want := wantRoutes[route.Route]
		if len(route.BodyBytes) != len(want) {
			t.Fatalf("%s histogram: %+v, want %+v", route.Route, route.BodyBytes, want)
		}
		for i, got := range route.BodyBytes {
			if got.LE != want[i].LE || math.Abs(got.Share-want[i].Share) > 1e-12 {
				t.Errorf("%s bucket %d: %+v, want %+v", route.Route, i, got, want[i])
			}
		}
	}
	if !strings.Contains(strings.Join(mix.About, " "), "including excluded pairs") {
		t.Errorf("the mix does not explain its route-only histograms: %q", mix.About)
	}

	badLabels := map[string]string{"route": "github", "le": "1024.0", "event": "check_run"}
	answer["data"].(map[string]any)["result"] = append(samples, map[string]any{
		"metric": badLabels, "value": []any{1796601600, "1"},
	})
	read, err = json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	if mix, err := buildMix(read, "event-bucket.json", "an invalid bucket"); err == nil || mix != nil || !strings.Contains(err.Error(), seriesText(badLabels)) || !strings.Contains(err.Error(), "exactly route and le") {
		t.Errorf("bucket with event: mix %+v, error %v, want refusal naming %s", mix, err, seriesText(badLabels))
	}
}

// Invalid labels, samples and cumulative histograms must fail before a mix is returned.
// Counts may be fractional, and zero-valued delivery cells create neither pairs nor exclusions.
func TestTheMixBuilderRefusesInvalidReadings(t *testing.T) {
	t.Parallel()
	const delivery = `{"metric":{"route":"github","event":"push","action":"none","hook":"1"},"value":[1796601600,"1.25"]}`
	const finite = `{"metric":{"route":"github","le":"1024.0"},"value":[1796601600,"0.25"]}`
	const inf = `{"metric":{"route":"github","le":"+Inf"},"value":[1796601600,"1.25"]}`
	valid := delivery + "," + finite + "," + inf
	rows := []struct {
		name, status, resultType, samples, want string
	}{
		{name: "failed answer", status: "error", samples: valid, want: "not success and vector"},
		{name: "matrix answer", resultType: "matrix", samples: valid, want: "not success and vector"},
		{name: "missing route", samples: strings.Replace(valid, `"route":"github",`, "", 1), want: `no "route" label`},
		{name: "missing event", samples: strings.Replace(valid, `"event":"push",`, "", 1), want: `no "event" label`},
		{name: "missing hook", samples: strings.Replace(valid, `,"hook":"1"`, "", 1), want: `no "hook" label`},
		{name: "missing action on push", samples: strings.Replace(valid, `"action":"none",`, "", 1), want: `no "action" label`},
		{name: "missing action on zero cell", samples: valid + `,{"metric":{"route":"github","event":"push","hook":"2"},"value":[1796601600,"0"]}`, want: `no "action" label`},
		{name: "empty action", samples: strings.Replace(valid, `"action":"none"`, `"action":""`, 1), want: "github/push/: an empty action"},
		{name: "action on Slack", samples: valid + `,{"metric":{"route":"slack","event":"message","action":"reaction_added","hook":"none"},"value":[1796601600,"1"]}`, want: "slack/message/reaction_added: the listener counts every Slack delivery with the action none"},
		{name: "unknown route", samples: strings.ReplaceAll(valid, `"github"`, `"unknown"`), want: "deliveries of"},
		{name: "bucket with action", samples: valid + `,{"metric":{"route":"github","le":"4096","action":"none"},"value":[1796601600,"1"]}`, want: "exactly route and le"},
		{name: "bucket with hook", samples: valid + `,{"metric":{"route":"github","le":"4096","hook":"1"},"value":[1796601600,"1"]}`, want: "exactly route and le"},
		{name: "bad sample length", samples: strings.Replace(valid, `[1796601600,"1.25"]`, `["1.25"]`, 1), want: "no [time, value] pair"},
		{name: "bad sample time", samples: strings.Replace(valid, `1796601600`, `"now"`, 1), want: "no [time, value] pair"},
		{name: "numeric sample count", samples: strings.Replace(valid, `"1.25"`, `1.25`, 1), want: "no [time, value] pair"},
		{name: "negative count", samples: strings.Replace(valid, `"1.25"`, `"-1"`, 1), want: "no count"},
		{name: "NaN count", samples: strings.Replace(valid, `"1.25"`, `"NaN"`, 1), want: "no count"},
		{name: "infinite count", samples: strings.Replace(valid, `"1.25"`, `"+Inf"`, 1), want: "no count"},
		{name: "unreadable count", samples: strings.Replace(valid, `"1.25"`, `"many"`, 1), want: "no count"},
		{name: "zero bound", samples: strings.Replace(valid, `"1024.0"`, `"0"`, 1), want: "no size"},
		{name: "NaN bound", samples: strings.Replace(valid, `"1024.0"`, `"NaN"`, 1), want: "no size"},
		{name: "negative bound", samples: strings.Replace(valid, `"1024.0"`, `"-Inf"`, 1), want: "no size"},
		{name: "missing finite bucket", samples: delivery + "," + inf, want: "no finite bucket"},
		{name: "missing infinity bucket", samples: delivery + "," + finite, want: "no positive +Inf"},
		{name: "falling buckets", samples: valid + `,{"metric":{"route":"github","le":"4096"},"value":[1796601600,"0.1"]}`, want: "below the bucket before it or above +Inf"},
		{name: "bucket exceeds infinity", samples: strings.Replace(valid, `"0.25"`, `"2"`, 1), want: "below the bucket before it or above +Inf"},
		{name: "no retained delivery", samples: strings.Replace(valid, `"none"`, `"other"`, 1), want: "no retained delivery"},
		{name: "excluded route without finite bucket", samples: valid + `,{"metric":{"route":"slack","event":"unknown","action":"none","hook":"none"},"value":[1796601600,"1"]},{"metric":{"route":"slack","le":"+Inf"},"value":[1796601600,"1"]}`, want: "route slack: the read holds no finite bucket"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			status, resultType := row.status, row.resultType
			if status == "" {
				status = "success"
			}
			if resultType == "" {
				resultType = "vector"
			}
			read := fmt.Sprintf(`{"status":%q,"data":{"resultType":%q,"result":[%s]}}`, status, resultType, row.samples)
			if mix, err := buildMix([]byte(read), "invalid.json", "a refusal test"); err == nil || mix != nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("mix %+v, error %v, want refusal containing %q", mix, err, row.want)
			}
		})
	}
	if mix, err := buildMix([]byte("{"), "not-json", "a refusal test"); err == nil || mix != nil {
		t.Errorf("non-JSON answer: mix %+v, error %v, want refusal", mix, err)
	}
	// The listener's zero cells include Slack's other, which counts no delivery and makes no pair.
	zero := `{"metric":{"route":"github","event":"check_run","action":"other","hook":"2"},"value":[1796601600,"0"]},` +
		`{"metric":{"route":"slack","event":"message","action":"other","hook":"none"},"value":[1796601600,"0"]}`
	read := fmt.Sprintf(`{"status":"success","data":{"resultType":"vector","result":[%s,%s]}}`, valid, zero)
	mix, err := buildMix([]byte(read), "fractional.json", "fractional counts and zero cells")
	if err != nil {
		t.Fatal(err)
	}
	if len(mix.Pairs) != 1 || mix.Pairs[0].Action != "none" || mix.Pairs[0].Share != 1 || len(mix.Excluded) != 0 || math.Abs(mix.route("github").BodyBytes[0].Share-1) > 1e-12 {
		t.Errorf("fractional counts and zero cells: %+v", mix)
	}
}

// The published Slack callback is a message; the generated app_mention is a mention under the
// listener's inner-event rule. A different kind, outer type or action cannot select those bodies.
func TestTheSlackPayloadUsesTheListenersKind(t *testing.T) {
	t.Parallel()
	cfg := generateConfig{slack: slackDir}
	for _, event := range []string{"message", "mention"} {
		key := pairKey{"slack", event, "none"}
		p, findings, err := loadPayload(cfg, nil, key)
		if err != nil {
			t.Fatal(err)
		}
		wantFile := "event_callback.json"
		if event == "mention" {
			wantFile = "payloads/derived/slack-mention.json"
		}
		doc, err := decodeJSON(p.natural)
		if err != nil {
			t.Fatal(err)
		}
		if p.key != key || p.file != wantFile || len(findings) != 0 ||
			padFields[event] != "event_context" || slackKind(doc) != event {
			t.Errorf("Slack %s: payload %+v, scan %v", event, p, findings)
		}
	}
	if p, _, err := loadPayload(cfg, nil, pairKey{"slack", "unknown", "none"}); err == nil || p != nil || !strings.Contains(err.Error(), "no generator body of Slack kind unknown") {
		t.Errorf("unknown Slack kind: payload %+v, error %v, want no generator body", p, err)
	}
	source, err := os.ReadFile(filepath.Join(slackDir, "event_callback.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, path, value, action string
	}{
		{name: "wrong outer type", path: "type", value: "url_verification", action: "none"},
		{name: "inner mention", path: "event.type", value: "app_mention", action: "none"},
		{name: "action on Slack pair", action: "reaction_added"},
		{name: "empty Slack action"},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc, err := decodeJSON(source)
			if err != nil {
				t.Fatal(err)
			}
			if row.path != "" {
				if err := setField(doc, row.path, row.value); err != nil {
					t.Fatal(err)
				}
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "event_callback.json"), compact(doc), 0o600); err != nil {
				t.Fatal(err)
			}
			if p, _, err := loadPayload(generateConfig{slack: dir}, nil, pairKey{"slack", "message", row.action}); err == nil || p != nil || !strings.Contains(err.Error(), "not slack/message/") {
				t.Errorf("payload %+v, error %v, want a kind/type refusal", p, err)
			}
		})
	}
}
