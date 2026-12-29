package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
)

func sightSameHeaders(a http.Header, callA sightCall, b http.Header, callB sightCall) bool {
	normalized := func(header http.Header, call sightCall) http.Header {
		kept := http.Header{}
		for name, values := range header {
			switch name {
			case "Date", "X-Request-Id", "Server-Timing", "Content-Length":
				continue
			}
			for _, value := range values {
				kept.Add(name, sightNormalized(value, call))
			}
		}
		return kept
	}
	return reflect.DeepEqual(normalized(a, callA), normalized(b, callB))
}

func sightNormalized(body string, call sightCall) string {
	for i, sent := range call.sent {
		if sent != "" && sent != "x" {
			body = strings.ReplaceAll(body, sent, fmt.Sprintf("<value %d>", i))
		}
	}
	return body
}

func heldMarkers(markers []string, call sightCall, body string) []string {
	longestFirst := slices.Clone(call.sent)
	slices.SortFunc(longestFirst, func(a, b string) int { return len(b) - len(a) })
	for _, sent := range longestFirst {
		if sent != sightHidden && sent != sightSeen && sent != "x" {
			body = strings.ReplaceAll(body, sent, "")
		}
	}
	var held []string
	for _, marker := range markers {
		if strings.Contains(body, marker) {
			held = append(held, marker)
		}
	}
	return held
}

func leakedFields(body string, markers []string, call sightCall) []string {
	holds := func(text string) bool { return len(heldMarkers(markers, call, text)) > 0 }
	if !holds(body) {
		return nil
	}
	var decoded any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		return []string{"(body)"}
	}
	found := map[string]bool{}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, inner := range value {
				if holds(key) {
					found[path+"{}"] = true
				}
				walk(strings.TrimPrefix(path+"."+key, "."), inner)
			}
		case []any:
			for _, inner := range value {
				walk(path+"[]", inner)
			}
		case string:
			if holds(value) {
				found[path] = true
			}
		}
	}
	walk("", decoded)
	fields := make([]string, 0, len(found))
	for field := range found {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	return fields
}
