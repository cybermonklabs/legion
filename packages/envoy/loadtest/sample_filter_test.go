package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func sampleFilterInput(t *testing.T, envelope any) string {
	t.Helper()
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sample.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSampleFilterKeepsOnlyEachStandInsFields(t *testing.T) {
	t.Parallel()
	const at = "2026-12-01T03:12:13.123456789Z"
	request := `time=` + at + ` msg="dispatch: request" method=GET route=/api/v1/credential-requests status=200 elapsed_ms=150 db_ms=10 db_wait_ms=20 roster_wait_ms=30`
	for kind, kept := range map[string]string{
		"chat":       `time=` + at + ` msg="going: the short answer's steps" steps="model 0-150 drew 7 spent 5"`,
		"gateway":    `time=` + at + ` msg="dispatch: model aid run" aid=define first_text_ms=20 whole_ms=150 refined_ms=0`,
		"broker":     request,
		"identity":   strings.Replace(strings.Replace(request, "/api/v1/credential-requests", "/auth/callback", 1), "status=200", "status=302", 1),
		"file-store": strings.Replace(request, "/api/v1/credential-requests", "/api/v2/artifacts/{id}/versions/{number}", 1),
		"embed":      strings.Replace(request, "/api/v1/credential-requests", "/api/v1/search", 1) + " search_shape=meaning-every",
		"legion":     `time=` + at + ` msg="legion intake: whole read" project=LGA ok=true stateSeq=5 stateId=s0 bytes=1000 duration=150ms error="record: \"quoted\" \\ backslash\nnext"`,
	} {
		t.Run(kind, func(t *testing.T) {
			original, err := parseLineFields(kept)
			if err != nil {
				t.Fatal(err)
			}
			private := []lineField{
				{Key: "caller", Value: "private caller \"quoted\" \\ backslash\nnext"},
				{Key: "address", Value: "192.0.2.55:1234"},
				{Key: "peer", Value: "[2001:db8::55]:443"},
				{Key: "user_agent", Value: "private-agent \"one\" \\ two\tthree"},
				{Key: "path", Value: "/private/path"},
			}
			fields := append([]lineField{}, private[:2]...)
			fields = append(fields, original...)
			fields = append(fields, private[2:]...)
			second := strings.Replace(renderLineFields(fields), at, "2026-12-01T03:12:14.123456789Z", 1)
			envelope := stubSample{Day: "2026-11-30", From: "2026-11-30T04:00:00Z", To: "2026-12-01T04:00:00Z", Source: "Cloud Logging: a named day's lines",
				Lines: mustRaw(t, renderLineFields(fields), second)}
			filtered, err := filterStandInSample(kind, sampleFilterInput(t, envelope))
			if err != nil {
				t.Fatal(err)
			}
			if filtered.Day != envelope.Day || filtered.From != envelope.From || filtered.To != envelope.To || filtered.Source != envelope.Source || len(filtered.Lines) != 2 {
				t.Fatalf("sample metadata or line count changed: %+v", filtered)
			}
			for i, raw := range filtered.Lines {
				var text string
				if err := json.Unmarshal(raw, &text); err != nil {
					t.Fatal(err)
				}
				got, err := parseLineFields(text)
				want := append([]lineField{}, original...)
				if i == 1 {
					want[0].Value = "2026-12-01T03:12:14.123456789Z"
				}
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("line %d changed required fields, their order or timing: %+v (%v), want %+v", i+1, got, err, want)
				}
				for _, field := range private {
					if strings.Contains(text, field.Value) || strings.Contains(text, field.Key+"=") {
						t.Errorf("line %d retained private %s", i+1, field.Key)
					}
				}
			}
			encoded, err := json.Marshal(filtered)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "filtered.json")
			if err := os.WriteFile(path, encoded, 0o600); err != nil {
				t.Fatal(err)
			}
			again, err := filterStandInSample(kind, path)
			if err != nil || !reflect.DeepEqual(again.Lines, filtered.Lines) {
				t.Errorf("filtering twice changed the sample (%v)", err)
			}
		})
	}
}

func TestSampleFilterKeepsMergeWindowTimingWithoutPrivateFields(t *testing.T) {
	t.Parallel()
	lines := []map[string]any{
		{"time": "2026-11-30T10:00:00.123456789Z", "message": "merge window: answered conflict questions", "duration": "150ms", "repo": "private/repository", "caller": "private@example.com"},
		{"time": "2026-11-30T11:00:00Z", "message": "merge window: answered forward-merge questions", "duration": "250ms", "peer": "192.0.2.1", "user_agent": "private browser"},
	}
	input := stubSample{Day: "2026-11-30", Source: "worker JSON", Lines: mustRaw(t, lines[0], lines[1])}
	out, err := filterStandInSample("merge-window", sampleFilterInput(t, input))
	if err != nil {
		t.Fatal(err)
	}
	for i, raw := range out.Lines {
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"time": lines[i]["time"], "message": lines[i]["message"], "duration": lines[i]["duration"]}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("line %d is %+v, want only %+v", i+1, got, want)
		}
	}
}

func TestSampleFilterRefusesMalformedInput(t *testing.T) {
	t.Parallel()
	const good = `time=2026-11-30T10:00:00Z msg="dispatch: request" method=GET route=/auth/callback status=302 elapsed_ms=150 db_ms=10 db_wait_ms=0 roster_wait_ms=0`
	for name, line := range map[string]string{
		"bad quoting":      good + ` caller="unterminated`,
		"duplicate timing": good + " elapsed_ms=200",
		"missing timing":   strings.Replace(good, " elapsed_ms=150", "", 1),
		"bad timing":       strings.Replace(good, "elapsed_ms=150", "elapsed_ms=soon", 1),
		"bad wait":         strings.Replace(good, "db_ms=10", "db_ms=-1", 1),
		"another day":      strings.Replace(good, "2026-11-30", "2026-12-01", 1),
	} {
		t.Run(name, func(t *testing.T) {
			input := stubSample{Day: "2026-11-30", Source: "a test", Lines: mustRaw(t, line)}
			if _, err := filterStandInSample("identity", sampleFilterInput(t, input)); err == nil {
				t.Error("malformed sample was accepted")
			}
		})
	}
	for _, envelope := range []any{
		map[string]any{"day": "not-a-day", "source": "a test", "lines": []string{good}},
		map[string]any{"day": "2026-11-30", "lines": []string{good}},
		map[string]any{"day": "2026-11-30", "source": "a test", "lines": []string{}},
		map[string]any{"day": "2026-11-30", "source": "a test", "from": "2026-11-30T04:00:00Z", "lines": []string{good}},
		map[string]any{"day": "2026-11-30", "source": "a test", "from": "2026-11-30T04:00:00Z", "to": "2026-12-02T04:00:00Z", "lines": []string{good}},
	} {
		if _, err := filterStandInSample("identity", sampleFilterInput(t, envelope)); err == nil {
			t.Errorf("invalid envelope was accepted: %+v", envelope)
		}
	}
	input := sampleFilterInput(t, stubSample{Day: "2026-11-30", Source: "a test", Lines: mustRaw(t, good)})
	if _, err := filterStandInSample("unknown", input); err == nil || !strings.Contains(err.Error(), "-kind") {
		t.Errorf("unknown kind gave %v, want a -kind error", err)
	}
	if err := runSampleFilter([]string{"-kind", "identity"}); err == nil || !strings.Contains(err.Error(), "-sample") {
		t.Errorf("missing sample gave %v", err)
	}
	oversize := filepath.Join(t.TempDir(), "oversize.json")
	if err := os.WriteFile(oversize, []byte(strings.Repeat(" ", stubSampleLimit+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := filterStandInSample("identity", oversize); err == nil || !strings.Contains(err.Error(), "1048576") {
		t.Errorf("sample over 1 MiB gave %v", err)
	}
}
