//go:build testhooks

package app_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestAWriteCountsOnceAtTwoAddressesThatShareTheirKeys sends one write at two addresses under one
// Idempotency-Key, as a program does that moved to the second while it waited for the answer of the
// first. An ended address is served by a server of an earlier build over the same database.
func TestAWriteCountsOnceAtTwoAddressesThatShareTheirKeys(t *testing.T) {
	t.Parallel()
	forPrograms := func(shared string) routing.Policy {
		return routing.Policy{
			Versions: routing.OnlyInternal, Internal: routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}}, SharedKeysOf: shared,
		}
	}
	served := openRemarks(t)
	both := served.serving(t,
		remarkOperation(http.MethodPost, "/projects/{key}/scratch-remarks", routing.Policy{Versions: routing.OnlyV2}),
		remarkOperation(http.MethodPut, "/projects/{key}/remarks", forPrograms("POST /api/v2/projects/{key}/scratch-remarks")))
	earlier := served.serving(t, remarkOperation(http.MethodPut, "/issues/{key}/check-in", routing.Policy{Versions: routing.OnlyV2}))
	later := served.serving(t, remarkOperation(http.MethodPost, "/projects/{key}/check-ins", forPrograms("PUT /api/v2/issues/{key}/check-in")))

	type address struct {
		server         apptest.Server
		method, target string
	}
	public := address{both, http.MethodPost, "/api/v2/projects/ACME/scratch-remarks"}
	internal := address{both, http.MethodPut, "/api/internal/projects/ACME/remarks"}
	var texts []string
	for index, sent := range []struct {
		why           string
		first, second address
	}{
		{"the public address first", public, internal},
		{"the internal address first", internal, public},
		{"an address that has ended since", address{earlier, http.MethodPut, "/api/v2/issues/ACME/check-in"}, address{later, http.MethodPost, "/api/internal/projects/ACME/check-ins"}},
	} {
		text, key := fmt.Sprintf("remark %d", index), fmt.Sprintf("a-moved-remark-%d", index)
		send := func(at address, text string) *httptest.ResponseRecorder {
			return sendRemark(t.Context(), at.server, at.method, at.target, text, key)
		}
		first, repeated := send(sent.first, text), send(sent.second, text)
		remarkAnswered(t, sent.why, first, http.StatusCreated, `"text":"`+text+`"`, false)
		remarkAnswered(t, sent.why+", repeated at the other", repeated, http.StatusCreated, `"text":"`+text+`"`, true)
		if repeated.Body.String() != first.Body.String() {
			t.Errorf("%s: the repeat answered %s, want the first answer %s", sent.why, repeated.Body, first.Body)
		}
		remarkAnswered(t, sent.why+", another text at the other", send(sent.second, "another"), http.StatusUnprocessableEntity, usedByMore, false)
		texts = append(texts, text)
		if stored, runs := served.stored(t), int(served.runs.Load()); !slices.Equal(stored, texts) || runs != len(texts) {
			t.Errorf("%s: %d runs stored %q, want %d that stored %q", sent.why, runs, stored, len(texts), texts)
		}
	}
}
