//go:build testhooks

package issues_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
)

const priorityIDFixturePath = "../../../../../../contracts/fixtures/priority-ids.json"

type priorityIDCase struct {
	Title string `json:"title"`
	ID    string `json:"id"`
}

func readPriorityIDCases(t *testing.T) []priorityIDCase {
	t.Helper()
	raw, err := os.ReadFile(priorityIDFixturePath)
	if err != nil {
		t.Fatalf("read the shared list of priority ids: %v", err)
	}
	var fixture struct {
		Description string           `json:"description"`
		Cases       []priorityIDCase `json:"cases"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("parse %s: %v", priorityIDFixturePath, err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatalf("%s holds no case, so it says nothing about the id a title derives", priorityIDFixturePath)
	}
	titleOf := make(map[string]string, len(fixture.Cases))
	for _, priorityCase := range fixture.Cases {
		if priorityCase.ID == "" {
			t.Fatalf("the case of the title %q names no id", priorityCase.Title)
		}
		if other, taken := titleOf[priorityCase.ID]; taken {
			t.Fatalf("the titles %q and %q both give the id %q, and one store holds one priority of an id",
				other, priorityCase.Title, priorityCase.ID)
		}
		titleOf[priorityCase.ID] = priorityCase.Title
	}
	return fixture.Cases
}

func TestPriorityIDFromTitle(t *testing.T) {
	t.Parallel()
	for _, priorityCase := range readPriorityIDCases(t) {
		title := priorityCase.Title
		id := issues.PriorityIDFromTitleForTest(title)
		if id != priorityCase.ID {
			t.Errorf("the title %q derives the id %q, want %q", title, id, priorityCase.ID)
		}
		if refusal := issues.PriorityIDRefusalForTest(id); refusal != "" {
			t.Errorf("the title %q derives the id %q, which priorityIDRefusal refuses: %s", title, id, refusal)
		}
	}
}

func TestPriorityIDFromTitleThroughTheRoute(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	var accepted []string
	for _, priorityCase := range readPriorityIDCases(t) {
		title := priorityCase.Title
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/priorities",
			map[string]any{"title": title}, "alice")
		if response.Code != http.StatusCreated {
			t.Errorf("the title %q: status=%d body=%.300s, want 201 under the id %q",
				title, response.Code, response.Body.String(), priorityCase.ID)
			continue
		}
		made := apitest.DecodeBody[displaymodel.Priority](t, response)
		if made.ID != priorityCase.ID {
			t.Errorf("the title %q is written under the id %q, want %q", title, made.ID, priorityCase.ID)
		}
		if made.Title != strings.TrimSpace(title) {
			t.Errorf("the title %q is written as %q, want it whole", title, made.Title)
		}
		accepted = append(accepted, made.ID)
	}

	named := strings.Repeat("n", issues.PriorityIDMaxForTest+1)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": named, "title": "A named id one past the bound"}, "alice")
	code, text := testserver.RefusalOf(t, response)
	if response.Code != http.StatusBadRequest || code != apicode.PriorityInput.V1Name() {
		t.Errorf("a create naming an id of %d characters: status=%d code=%s error=%.300q, want 400 %s",
			len(named), response.Code, code, text, apicode.PriorityInput.V1Name())
	}
	for _, keyword := range []string{core.NoAdvancesFilterForTest, core.AnyAdvancesFilterForTest} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/priorities",
			map[string]any{"id": keyword, "title": "A named keyword"}, "alice")
		if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != apicode.PriorityInput.V1Name() {
			t.Errorf("a create naming the id %q: status=%d code=%s error=%.300q, want 400 %s",
				keyword, response.Code, code, text, apicode.PriorityInput.V1Name())
		}
	}

	var written int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from priority_nodes where kind = $1`,
		prioritystore.KindPriority).Scan(&written); err != nil {
		t.Fatalf("count the priorities: %v", err)
	}
	if written != len(accepted) {
		t.Errorf("the store holds %d priorities, want the %d the accepted titles wrote", written, len(accepted))
	}
	listed := listedPriorityIDs(t, handler)
	slices.Sort(listed)
	slices.Sort(accepted)
	if !slices.Equal(listed, accepted) {
		t.Errorf("the live priorities are %q, want only the ids the accepted titles wrote, %q", listed, accepted)
	}
}
