//go:build testhooks

package issues_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// TestIssueTitlesAreCappedOnCreateAndRetitle creates and retitles at the cap with the longest
// titles in bytes the cap admits: IssueTitleMax ideographs of 3 bytes each, distinct, so that no
// compression of an index tuple shrinks them below the 2,704 bytes a btree row holds.
func TestIssueTitlesAreCappedOnCreateAndRetitle(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "CAP", "name": "Cap"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	type issue struct {
		Key   string `json:"key"`
		Title string `json:"title"`
	}
	create := func(title string) issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CAP", "title": title, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create a title of %d units: status=%d body=%.300s", text.Units16(title), response.Code, response.Body.String())
		}
		return apitest.DecodeBody[issue](t, response)
	}
	read := func(key string) issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%.300s", key, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[issue](t, response)
	}
	count := func() int {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CAP", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list CAP: status=%d body=%.300s", response.Code, response.Body.String())
		}
		return len(apitest.DecodeBody[[]issue](t, response))
	}

	atLimit := distinctIdeographs(1)
	created := create("  " + atLimit + "  ")
	if created.Title != atLimit {
		t.Fatalf("created title is %d units, want the %d it was sent without its spaces", text.Units16(created.Title), contracts.IssueTitleMax)
	}
	retitledTo := distinctIdeographs(2)
	retitled := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"title": " " + retitledTo + " "}, "alice")
	if retitled.Code != http.StatusOK {
		t.Fatalf("retitle at the limit: status=%d body=%.300s", retitled.Code, retitled.Body.String())
	}
	if title := read(created.Key).Title; title != retitledTo {
		t.Fatalf("retitled title is %d units, want %d", text.Units16(title), contracts.IssueTitleMax)
	}
	issues := count()

	for name, test := range apitest.OverCapCases(contracts.IssueTitleMax) {
		t.Run(name, func(t *testing.T) {
			creation := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CAP", "title": test.Text, "force": true}, "alice")
			testserver.AssertCapExceeded(t, "create", creation, "title", test.Length, contracts.IssueTitleMax, "")
			retitled := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"title": test.Text}, "alice")
			testserver.AssertCapExceeded(t, "retitle", retitled, "title", test.Length, contracts.IssueTitleMax, "")
			if after := count(); after != issues {
				t.Fatalf("the refused creation left %d issues in CAP, want %d", after, issues)
			}
			if title := read(created.Key).Title; title != retitledTo {
				t.Fatalf("the refused retitle left a title of %d units, want the %d it had", text.Units16(title), contracts.IssueTitleMax)
			}
		})
	}
}

func distinctIdeographs(seed uint32) string {
	const first, span = 0x4e00, 0x9fff - 0x4e00 + 1
	seen := make(map[rune]bool, contracts.IssueTitleMax)
	var title strings.Builder
	for x := seed; len(seen) < contracts.IssueTitleMax; {
		x = x*1664525 + 1013904223
		if r := rune(first + x%span); !seen[r] {
			seen[r] = true
			title.WriteRune(r)
		}
	}
	return title.String()
}
