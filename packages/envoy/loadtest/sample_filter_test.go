package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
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
		"legion":     `time=` + at + ` msg="legion intake: whole read" project=LGA ok=true stateSeq=5 stateId=s0 bytes=1000 duration=150ms error="record: failure details withheld"`,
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

func TestSampleFilterKeepsRequestTimingFromEachForm(t *testing.T) {
	t.Parallel()
	for kind, route := range map[string]string{
		"broker":     "/api/v1/credential-requests",
		"identity":   "/auth/callback",
		"file-store": "/api/v2/artifacts/{id}/versions/{number}",
		"embed":      "/api/v1/search",
	} {
		t.Run(kind, func(t *testing.T) {
			status := "200"
			textShape, jsonShape := "", ""
			if kind == "identity" {
				status = "302"
			}
			if kind == "embed" {
				textShape, jsonShape = " search_shape=meaning-every", `,"search_shape":"meaning-every"`
			}
			first := `time=2026-12-01T03:12:13.123456789Z msg="dispatch: request" method=GET route=` + route + ` status=` + status + ` elapsed_ms=150 db_ms=10 db_wait_ms=20 roster_wait_ms=30` + textShape
			second := strings.Replace(strings.Replace(first, "03:12:13.", "03:12:14.", 1), "elapsed_ms=150", "elapsed_ms=300", 1)
			object := `{"time":"2026-12-01T03:12:13.123456789Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"` + route + `","status":` + status + `,"elapsed_ms":150,"db_ms":10,"db_wait_ms":20,"roster_wait_ms":30` + jsonShape +
				`,"caller":"private@example.com","credential":"private-token","address":"192.0.2.55","peer":"2001:db8::55","user_agent":"private-browser","path":"/private/path","details":{"secret":"private-details"}}`
			nextObject := strings.Replace(strings.Replace(object, "03:12:13.", "03:12:14.", 1), `"elapsed_ms":150`, `"elapsed_ms":300`, 1)
			for form, lines := range map[string][]json.RawMessage{
				"text":         mustRaw(t, first+` caller=private@example.com credential=private-token address=192.0.2.55 peer=2001:db8::55 user_agent=private-browser path=/private/path`, second+` caller=private@example.com`),
				"object":       mustRaw(t, json.RawMessage(object), json.RawMessage(nextObject)),
				"encoded JSON": mustRaw(t, object, nextObject),
				"JSON msg":     mustRaw(t, json.RawMessage(strings.Replace(object, `"message":`, `"msg":`, 1)), json.RawMessage(strings.Replace(nextObject, `"message":`, `"msg":`, 1))),
			} {
				t.Run(form, func(t *testing.T) {
					input := stubSample{Day: "2026-11-30", From: "2026-11-30T04:00:00Z", To: "2026-12-01T04:00:00Z", Source: "a request sample", Lines: lines}
					got, err := filterStandInSample(kind, sampleFilterInput(t, input))
					if err != nil {
						t.Fatal(err)
					}
					if got.Day != input.Day || got.From != input.From || got.To != input.To || got.Source != input.Source {
						t.Fatalf("sample metadata changed: %+v", got)
					}
					if want := mustRaw(t, first, second); !reflect.DeepEqual(got.Lines, want) {
						t.Fatalf("filtered lines are %s, want only the measured request fields %s", got.Lines, want)
					}
					also := []string(nil)
					if kind == "embed" {
						also = []string{"search_shape"}
					}
					times, err := stubRequestLines(got, also...)
					if err != nil {
						t.Fatal(err)
					}
					if len(times) != 2 || times[0].outside != 90*time.Millisecond || times[1].outside != 240*time.Millisecond ||
						times[0].line.Route != route || times[1].line.Route != route {
						t.Fatalf("filtered request times and routes are %+v, want 90ms and 240ms for %s", times, route)
					}
					again, err := filterStandInSample(kind, sampleFilterInput(t, got))
					if err != nil || !reflect.DeepEqual(again.Lines, got.Lines) {
						t.Errorf("filtering the normalized sample changed it: %+v (%v)", again.Lines, err)
					}
				})
			}
		})
	}
}

func TestSampleFilterRefusesMalformedJSONRequests(t *testing.T) {
	t.Parallel()
	const good = `{"time":"2026-11-30T10:00:00Z","message":"dispatch: request","method":"GET","route":"/auth/callback","status":302,"elapsed_ms":150,"db_ms":10,"db_wait_ms":20,"roster_wait_ms":30}`
	for name, line := range map[string]string{
		"duplicate timing":  strings.Replace(good, `"elapsed_ms":150`, `"elapsed_ms":150,"elapsed_ms":200`, 1),
		"duplicate private": strings.Replace(good, `}`, `,"caller":"one","caller":"two"}`, 1),
		"message aliases":   strings.Replace(good, `"message":"dispatch: request"`, `"message":"dispatch: request","msg":"dispatch: request"`, 1),
		"missing message":   strings.Replace(good, `"message":"dispatch: request",`, "", 1),
		"missing time":      strings.Replace(good, `"time":"2026-11-30T10:00:00Z",`, "", 1),
		"missing method":    strings.Replace(good, `"method":"GET",`, "", 1),
		"missing route":     strings.Replace(good, `"route":"/auth/callback",`, "", 1),
		"missing status":    strings.Replace(good, `"status":302,`, "", 1),
		"missing timing":    strings.Replace(good, `"elapsed_ms":150,`, "", 1),
		"missing database":  strings.Replace(good, `"db_ms":10,`, "", 1),
		"missing db wait":   strings.Replace(good, `"db_wait_ms":20,`, "", 1),
		"missing roster":    strings.Replace(good, `,"roster_wait_ms":30`, "", 1),
		"time number":       strings.Replace(good, `"time":"2026-11-30T10:00:00Z"`, `"time":123`, 1),
		"message number":    strings.Replace(good, `"message":"dispatch: request"`, `"message":123`, 1),
		"method boolean":    strings.Replace(good, `"method":"GET"`, `"method":true`, 1),
		"route null":        strings.Replace(good, `"route":"/auth/callback"`, `"route":null`, 1),
		"status string":     strings.Replace(good, `"status":302`, `"status":"302"`, 1),
		"timing string":     strings.Replace(good, `"elapsed_ms":150`, `"elapsed_ms":"150"`, 1),
		"database object":   strings.Replace(good, `"db_ms":10`, `"db_ms":{"ms":10}`, 1),
		"db wait null":      strings.Replace(good, `"db_wait_ms":20`, `"db_wait_ms":null`, 1),
		"roster boolean":    strings.Replace(good, `"roster_wait_ms":30`, `"roster_wait_ms":false`, 1),
		"timing fraction":   strings.Replace(good, `"elapsed_ms":150`, `"elapsed_ms":150.5`, 1),
		"warning":           strings.Replace(good, `"message":"dispatch: request"`, `"message":"dispatch: request warning"`, 1),
		"error":             strings.Replace(good, `"message":"dispatch: request"`, `"message":"dispatch: request error"`, 1),
		"other message":     strings.Replace(good, `"message":"dispatch: request"`, `"message":"dispatch: model aid run"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			for form, lines := range map[string][]any{
				"object":       {json.RawMessage(good), json.RawMessage(line), json.RawMessage(good)},
				"encoded JSON": {good, line, good},
			} {
				t.Run(form, func(t *testing.T) {
					path := writeStubSample(t, "2026-11-30", "a request sample", lines...)
					if _, err := filterStandInSample("identity", path); err == nil {
						t.Error("sample-filter accepted a malformed request")
					}
					optional := name == "missing timing" || name == "missing database" || name == "missing db wait" || name == "missing roster"
					opts, err := stubIdentityArgs([]string{"-describe", "-sample", path})
					if optional {
						if err != nil || opts.answerTime.Answers != 3 || opts.answerTime.P50Seconds != 0.09 {
							t.Errorf("stub-identity read %+v (%v), want three sampled answers with a 90ms median", opts.answerTime, err)
						}
					} else if err == nil {
						t.Error("stub-identity accepted a malformed request")
					}
				})
			}
		})
	}
	for _, line := range []string{good[:len(good)-1], good + good, `null`, `[]`} {
		path := writeStubSample(t, "2026-11-30", "a request sample", line)
		if _, err := filterStandInSample("identity", path); err == nil {
			t.Errorf("sample-filter accepted malformed JSON %q", line)
		}
		if _, err := stubIdentityArgs([]string{"-describe", "-sample", path}); err == nil {
			t.Errorf("stub-identity accepted malformed JSON %q", line)
		}
	}
	embed := strings.Replace(strings.Replace(good, "/auth/callback", "/api/v1/search", 1), `"status":302`, `"status":200`, 1)
	for _, shape := range []string{``, `,"search_shape":123`, `,"search_shape":null`} {
		line := strings.TrimSuffix(embed, "}") + shape + "}"
		path := writeStubSample(t, "2026-11-30", "a request sample", json.RawMessage(line))
		if _, err := filterStandInSample("embed", path); err == nil {
			t.Errorf("sample-filter accepted a missing or non-string search shape: %s", line)
		}
		if _, err := stubEmbedArgs([]string{"-describe", "-sample", path}); err == nil {
			t.Errorf("stub-embed accepted a missing or non-string search shape: %s", line)
		}
	}
	const marker = "private-input-sentinel"
	for _, line := range []string{
		strings.Replace(good, `"db_ms":10`, `"db_ms":{"secret":"`+marker+`"}`, 1),
		strings.Replace(good, `"time":"2026-11-30T10:00:00Z"`, `"time":"`+marker+`"`, 1),
		good + ` {"secret":"` + marker + `"}`,
		`time=2026-11-30T10:00:00Z msg="dispatch: request" ` + marker,
		`time=2026-11-30T10:00:00Z msg="dispatch: request" caller="` + marker,
	} {
		path := writeStubSample(t, "2026-11-30", "a request sample", line)
		if _, err := filterStandInSample("identity", path); err == nil || strings.Contains(err.Error(), marker) {
			t.Errorf("malformed request was accepted or its diagnostic exposed the private marker: %v", err)
		}
	}
	path := writeStubSample(t, "2026-11-30", "a request sample",
		json.RawMessage(strings.TrimSuffix(embed, "}")+`,"search_shape":"`+marker+`"}`))
	if _, err := filterStandInSample("embed", path); err == nil || strings.Contains(err.Error(), marker) {
		t.Errorf("invalid search shape was accepted or its diagnostic exposed the private marker: %v", err)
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
		"warning":          strings.Replace(good, `msg="dispatch: request"`, `msg="dispatch: request warning"`, 1),
		"error":            strings.Replace(good, `msg="dispatch: request"`, `msg="dispatch: request error"`, 1),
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

func TestSampleFilterKeepsNonRequestKindsInTheirOwnFormat(t *testing.T) {
	t.Parallel()
	for kind, line := range map[string]struct {
		text, object string
	}{
		"chat": {
			text:   `time=2026-11-30T10:00:00Z msg="going: the short answer's steps" steps="model 0-150 drew 7 spent 5"`,
			object: `{"time":"2026-11-30T10:00:00Z","msg":"going: the short answer's steps","steps":"model 0-150 drew 7 spent 5"}`,
		},
		"gateway": {
			text:   `time=2026-11-30T10:00:00Z msg="dispatch: model aid run" aid=define first_text_ms=20 whole_ms=150 refined_ms=0`,
			object: `{"time":"2026-11-30T10:00:00Z","msg":"dispatch: model aid run","aid":"define","first_text_ms":20,"whole_ms":150,"refined_ms":0}`,
		},
		"legion": {
			text:   `time=2026-11-30T10:00:00Z msg="legion intake: whole read" project=LGA ok=true stateSeq=5 stateId="{\"node\":\"s0\"}" bytes=1000 duration=150ms`,
			object: `{"time":"2026-11-30T10:00:00Z","msg":"legion intake: whole read","project":"LGA","ok":true,"stateSeq":5,"stateId":"{\"node\":\"s0\"}","bytes":1000,"duration":"150ms"}`,
		},
	} {
		t.Run(kind, func(t *testing.T) {
			if _, err := filterStandInSample(kind, writeStubSample(t, "2026-11-30", "a test", json.RawMessage(line.object))); err == nil || !strings.Contains(err.Error(), "not a text line") {
				t.Errorf("%s accepted a JSON object sample or refused it otherwise: %v", kind, err)
			}
			if _, err := filterStandInSample(kind, writeStubSample(t, "2026-11-30", "a test", line.object)); err == nil || !strings.Contains(err.Error(), "line 1 has malformed text fields") {
				t.Errorf("%s did not parse the JSON-encoded string as legacy text: %v", kind, err)
			}
			filtered, err := filterStandInSample(kind, writeStubSample(t, "2026-11-30", "a test", line.text))
			if err != nil {
				t.Fatal(err)
			}
			if want := mustRaw(t, line.text); !reflect.DeepEqual(filtered.Lines, want) {
				t.Errorf("legacy fields changed: %s, want %s", filtered.Lines, want)
			}
		})
	}
}

func TestRequestStandInsReadEachSampleForm(t *testing.T) {
	t.Parallel()
	for kind, c := range map[string]struct {
		route, status, key string
		read               func(string) (*stubDraws[time.Duration], standIn, error)
	}{
		"broker": {
			route: "/api/v1/credential-requests", status: "200", key: stubBrokerPending,
			read: func(path string) (*stubDraws[time.Duration], standIn, error) {
				opts, err := stubBrokerArgs([]string{"-describe", "-sample", path})
				return opts.draws, opts.answerTime, err
			},
		},
		"identity": {
			route: "/auth/callback", status: "302", key: stubIdentityKey,
			read: func(path string) (*stubDraws[time.Duration], standIn, error) {
				opts, err := stubIdentityArgs([]string{"-describe", "-sample", path})
				return opts.delays, opts.answerTime, err
			},
		},
		"file-store": {
			route: "/api/v2/artifacts/{id}/versions/{number}", status: "200", key: stubFileStoreMedia,
			read: func(path string) (*stubDraws[time.Duration], standIn, error) {
				opts, err := stubFileStoreArgs([]string{"-describe", "-sample", path})
				return opts.draws, opts.answerTime, err
			},
		},
		"embed": {
			route: "/api/v1/search", status: "200",
			read: func(path string) (*stubDraws[time.Duration], standIn, error) {
				opts, err := stubEmbedArgs([]string{"-describe", "-sample", path})
				return opts.draws, opts.answerTime, err
			},
		},
	} {
		t.Run(kind, func(t *testing.T) {
			text := `time=2026-11-30T10:00:00.123456789Z msg="dispatch: request" method=GET route=` + c.route + ` status=` + c.status + ` elapsed_ms=150 db_ms=10 db_wait_ms=20 roster_wait_ms=30`
			object := `{"time":"2026-11-30T10:00:00.123456789Z","message":"dispatch: request","method":"GET","route":"` + c.route + `","status":` + c.status + `,"elapsed_ms":150,"db_ms":10,"db_wait_ms":20,"roster_wait_ms":30}`
			if kind == "embed" {
				text += " search_shape=meaning-every"
				object = strings.TrimSuffix(object, "}") + `,"search_shape":"meaning-every"}`
			}
			secondText := strings.Replace(text, "elapsed_ms=150", "elapsed_ms=300", 1)
			secondObject := strings.Replace(object, `"elapsed_ms":150`, `"elapsed_ms":300`, 1)
			for form, lines := range map[string][]json.RawMessage{
				"text":         mustRaw(t, text, secondText),
				"object":       mustRaw(t, json.RawMessage(object), json.RawMessage(secondObject)),
				"encoded JSON": mustRaw(t, object, secondObject),
				"mixed":        mustRaw(t, text, json.RawMessage(secondObject)),
				"JSON msg":     mustRaw(t, json.RawMessage(strings.Replace(object, `"message":`, `"msg":`, 1)), json.RawMessage(strings.Replace(secondObject, `"message":`, `"msg":`, 1))),
			} {
				t.Run(form, func(t *testing.T) {
					path := sampleFilterInput(t, stubSample{Day: "2026-11-30", Source: "a request sample", Lines: lines})
					draws, timing, err := c.read(path)
					if err != nil {
						t.Fatal(err)
					}
					if timing.AnswerTime != standInSample || timing.Day != "2026-11-30" || timing.Source != "a request sample" ||
						timing.Answers != 2 || timing.P50Seconds != 0.09 || timing.P95Seconds != 0.24 {
						t.Errorf("answer timing is %+v, want two answers at p50 0.09s and p95 0.24s", timing)
					}
					want := map[string][]time.Duration{c.key: {90 * time.Millisecond, 240 * time.Millisecond}}
					if !reflect.DeepEqual(draws.byKind, want) {
						t.Errorf("route timings are %+v, want %+v", draws.byKind, want)
					}
				})
			}
			for _, optional := range []struct {
				text, object string
				want         time.Duration
			}{
				{" db_ms=10", `,"db_ms":10`, 100 * time.Millisecond},
				{" db_wait_ms=20", `,"db_wait_ms":20`, 110 * time.Millisecond},
				{" roster_wait_ms=30", `,"roster_wait_ms":30`, 120 * time.Millisecond},
				{" elapsed_ms=150", `,"elapsed_ms":150`, 0},
			} {
				for form, line := range map[string]any{
					"text":         strings.Replace(text, optional.text, "", 1),
					"object":       json.RawMessage(strings.Replace(object, optional.object, "", 1)),
					"encoded JSON": strings.Replace(object, optional.object, "", 1),
				} {
					sample := stubSample{Day: "2026-11-30", Source: "a request sample", Lines: mustRaw(t, line)}
					also := []string(nil)
					if kind == "embed" {
						also = []string{"search_shape"}
					}
					got, err := stubRequestLines(sample, also...)
					if err != nil || len(got) != 1 || got[0].outside != optional.want {
						t.Fatalf("%s without %s gave %+v (%v), want residual %s", form, optional.text, got, err, optional.want)
					}
					if optional.want > 0 {
						_, timing, err := c.read(sampleFilterInput(t, sample))
						if err != nil || timing.P50Seconds != optional.want.Seconds() || timing.P95Seconds != optional.want.Seconds() {
							t.Fatalf("%s without %s gave %+v (%v), want sampled residual %s", form, optional.text, timing, err, optional.want)
						}
					}
					if _, err := filterStandInSample(kind, sampleFilterInput(t, sample)); err == nil {
						t.Errorf("sample-filter accepted %s without %s", form, optional.text)
					}
				}
			}
			for form, private := range map[string]any{
				"text":         text + " caller=private@example.com",
				"object":       json.RawMessage(strings.TrimSuffix(object, "}") + `,"caller":"private@example.com"}`),
				"encoded JSON": strings.TrimSuffix(object, "}") + `,"caller":"private@example.com"}`,
			} {
				if _, _, err := c.read(writeStubSample(t, "2026-11-30", "a request sample", private)); err == nil || !strings.Contains(err.Error(), "line 1 holds caller") {
					t.Errorf("%s accepted a private caller or refused it otherwise: %v", form, err)
				}
			}
			for _, message := range []string{"dispatch: request warning", "dispatch: request error", "dispatch: model aid run"} {
				for form, line := range map[string]any{
					"text":         strings.Replace(text, `msg="dispatch: request"`, `msg="`+message+`"`, 1),
					"object":       json.RawMessage(strings.Replace(object, `"message":"dispatch: request"`, `"message":"`+message+`"`, 1)),
					"encoded JSON": strings.Replace(object, `"message":"dispatch: request"`, `"message":"`+message+`"`, 1),
				} {
					if _, _, err := c.read(writeStubSample(t, "2026-11-30", "a request sample", line)); err == nil || !strings.Contains(err.Error(), "no request line") {
						t.Errorf("%s accepted %q or refused it otherwise: %v", form, message, err)
					}
				}
			}
		})
	}
}

//nolint:paralleltest // it replaces the process's stdout.
func TestSampleFilterCommandReadsRequestSamples(t *testing.T) {
	const object = `{"time":"2026-11-30T10:00:00Z","message":"dispatch: request","method":"GET","route":"/auth/callback","status":302,"elapsed_ms":150,"db_ms":10,"db_wait_ms":20,"roster_wait_ms":30,"caller":"private@example.com"}`
	const text = `time=2026-11-30T10:00:00Z msg="dispatch: request" method=GET route=/auth/callback status=302 elapsed_ms=150 db_ms=10 db_wait_ms=20 roster_wait_ms=30`
	for form, line := range map[string]any{"object": json.RawMessage(object), "encoded JSON": object, "text": text + " caller=private@example.com"} {
		t.Run(form, func(t *testing.T) {
			path := writeStubSample(t, "2026-11-30", "a request sample", line)
			output, err := os.CreateTemp(t.TempDir(), "stdout")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = output.Close() }()
			run := func(args []string) error {
				stdout := os.Stdout
				os.Stdout = output
				defer func() { os.Stdout = stdout }()
				return runSampleFilter(args)
			}
			if err := run([]string{"-kind", "identity", "-sample", path}); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(output.Name())
			if err != nil {
				t.Fatal(err)
			}
			var sample stubSample
			if err := json.Unmarshal(raw, &sample); err != nil {
				t.Fatalf("sample-filter wrote no sample JSON: %v", err)
			}
			if sample.Day != "2026-11-30" || sample.Source != "a request sample" || !reflect.DeepEqual(sample.Lines, mustRaw(t, text)) {
				t.Fatalf("sample-filter wrote %+v, want the sanitized callback sample", sample)
			}
			opts, err := stubIdentityArgs([]string{"-describe", "-sample", output.Name()})
			if err != nil || opts.answerTime.Answers != 1 || opts.answerTime.P50Seconds != 0.09 || opts.answerTime.P95Seconds != 0.09 {
				t.Errorf("stub-identity read %+v (%v), want one 90ms answer from sample-filter's output", opts.answerTime, err)
			}
			for _, message := range []string{"dispatch: request warning", "dispatch: request error"} {
				bad := strings.Replace(object, `"message":"dispatch: request"`, `"message":"`+message+`"`, 1)
				badPath := writeStubSample(t, "2026-11-30", "a request sample", json.RawMessage(bad))
				if err := run([]string{"-kind", "identity", "-sample", badPath}); err == nil {
					t.Errorf("sample-filter accepted %q", message)
				}
				after, err := os.ReadFile(output.Name())
				if err != nil || string(after) != string(raw) {
					t.Errorf("sample-filter wrote output for refused %q (%v)", message, err)
				}
			}
			const marker = "private-input-sentinel"
			for _, bad := range []string{
				strings.Replace(object, `"db_ms":10`, `"db_ms":{"secret":"`+marker+`"}`, 1),
				strings.Replace(object, `"time":"2026-11-30T10:00:00Z"`, `"time":"`+marker+`"`, 1),
				text + ` caller="` + marker,
				text + " " + marker,
			} {
				badPath := writeStubSample(t, "2026-11-30", "a request sample", bad)
				if err := run([]string{"-kind", "identity", "-sample", badPath}); err == nil || strings.Contains(err.Error(), marker) {
					t.Errorf("sample-filter accepted malformed private input or exposed it: %v", err)
				}
				after, err := os.ReadFile(output.Name())
				if err != nil || string(after) != string(raw) {
					t.Errorf("sample-filter wrote output for refused private input (%v)", err)
				}
			}
		})
	}
}
