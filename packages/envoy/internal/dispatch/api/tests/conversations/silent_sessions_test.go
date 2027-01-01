//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func silentSessions(count int) (ids []string, rows string) {
	records := make([]string, count)
	for index := range records {
		ids = append(ids, fmt.Sprintf("silent-%03d", index))
		records[index] = fmt.Sprintf(`{"session_id":%q,"title":"Silent %03d","capabilities":["btw","steer"],"state":"stopped","last_seen":100}`, ids[index], index)
	}
	return ids, "[" + strings.Join(records, ",") + "]"
}

func heldUntilEveryReadArrives(t *testing.T, reads int) (hold func(http.ResponseWriter, *http.Request) bool, arrived *atomic.Int32) {
	t.Helper()
	giveUp := testwait.Context(t)
	arrived = &atomic.Int32{}
	all := make(chan struct{})
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			return false
		}
		if arrived.Add(1) == int32(reads) {
			close(all)
		}
		select {
		case <-all:
			return false
		case <-giveUp.Done():
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		case <-r.Context().Done():
			return true
		}
	}, arrived
}
