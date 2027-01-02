//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

const daemonDirectReplies = "POST /api/v2/comments/{id}/direct-replies"

func daemonClientWrites(t *testing.T) map[string]bool {
	t.Helper()
	const list = "../../../../../../daemon/internal/dispatch/testdata/call-routes.json"
	raw, err := os.ReadFile(list)
	if err != nil {
		t.Fatalf("read the routes of the daemon's client: %v", err)
	}
	var calls map[string][]string
	if err := json.Unmarshal(raw, &calls); err != nil {
		t.Fatalf("decode %s: %v", list, err)
	}
	writes := map[string]bool{}
	for _, routes := range calls {
		for _, route := range routes {
			if !strings.HasPrefix(route, http.MethodGet+" ") {
				writes[route] = true
			}
		}
	}
	if len(writes) == 0 {
		t.Fatalf("%s names no route that the daemon's client writes to", list)
	}
	return writes
}
