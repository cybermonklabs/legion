//go:build testhooks

package plain_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

type v1MaskedSpan struct {
	start, end int
	path       string
}

func maskV1Answer(t *testing.T, body []byte, members []apitest.VolatileMember) ([]byte, map[string]string) {
	t.Helper()
	var spans []v1MaskedSpan
	masked := map[string]string{}
	for _, member := range members {
		if member.Path == "" || member.Reason == "" {
			t.Fatal("a volatile member needs a path and a reason")
		}
		before := len(spans)
		decoder := json.NewDecoder(bytes.NewReader(body))
		if err := v1FindMaskedSpans(decoder, body, strings.Split(member.Path, "."), member.Path, &spans); err != nil {
			t.Fatalf("find volatile member %s: %v", member.Path, err)
		}
		if len(spans) > before {
			masked[member.Path] = member.Reason
		}
	}
	if len(spans) == 0 {
		return body, nil
	}
	slices.SortFunc(spans, func(a, b v1MaskedSpan) int { return a.start - b.start })
	var result bytes.Buffer
	last := 0
	for _, span := range spans {
		if span.start < last {
			t.Fatalf("overlapping volatile members at %s", span.path)
		}
		result.Write(body[last:span.start])
		mark, _ := json.Marshal("<volatile: " + span.path + ">")
		result.Write(mark)
		last = span.end
	}
	result.Write(body[last:])
	return result.Bytes(), masked
}

func v1FindMaskedSpans(d *json.Decoder, body []byte, path []string, name string, spans *[]v1MaskedSpan) error {
	start := int(d.InputOffset())
	for start < len(body) && bytes.IndexByte([]byte(" \n\r\t,:"), body[start]) >= 0 {
		start++
	}
	var value json.RawMessage
	if start == len(body) || len(path) == 0 || body[start] != '{' && (body[start] != '[' || path[0] != "*") {
		if err := d.Decode(&value); err != nil {
			return err
		}
		if len(path) == 0 {
			*spans = append(*spans, v1MaskedSpan{start, int(d.InputOffset()), name})
		}
		return nil
	}
	if _, err := d.Token(); err != nil {
		return err
	}
	for d.More() {
		match := path[0] == "*"
		if body[start] == '{' {
			key, err := d.Token()
			if err != nil {
				return err
			}
			match = match || key == path[0]
		}
		if match {
			if err := v1FindMaskedSpans(d, body, path[1:], name, spans); err != nil {
				return err
			}
		} else if err := d.Decode(&value); err != nil {
			return err
		}
	}
	_, err := d.Token()
	return err
}

func TestV1AnswerMaskKeepsEveryOtherByte(t *testing.T) {
	t.Parallel()
	const before = "{ \"items\" : [{\"at\": \"before\", \"n\":1e+00},{\"at\":null}],\"scopes\": [\"person\", \"read\"] }\n"
	const mark = `"\u003cvolatile: items.*.at\u003e"`
	const want = "{ \"items\" : [{\"at\": " + mark + ", \"n\":1e+00},{\"at\":" + mark + "}],\"scopes\": [\"person\", \"read\"] }\n"
	body, masked := maskV1Answer(t, []byte(before), []apitest.VolatileMember{{Path: "items.*.at", Reason: apitest.ReadTime}, {Path: "missing", Reason: apitest.ReadTime}})
	if string(body) != want {
		t.Fatalf("masked bytes:\n got %q\nwant %q", body, want)
	}
	if !maps.Equal(masked, map[string]string{"items.*.at": apitest.ReadTime}) {
		t.Fatalf("mask report = %v, want just items.*.at and its reason", masked)
	}
}
