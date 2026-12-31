//go:build testhooks

package zzab_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestZZRead(t *testing.T) {
	database, err := store.Open(context.Background(), os.Getenv("ZZ_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	reads, _ := strconv.Atoi(os.Getenv("ZZ_READS"))
	for _, path := range os.Args[slices.Index(os.Args, "--")+1:] {
		var spent []float64
		var status, size int
		for n := range reads + 3 {
			request := httptest.NewRequest(http.MethodGet, path, http.NoBody)
			request.Header.Set("X-Dispatch-User", "alice")
			answer := httptest.NewRecorder()
			started := time.Now()
			handler.ServeHTTP(answer, request)
			if n >= 3 {
				spent = append(spent, float64(time.Since(started).Microseconds())/1000)
			}
			status, size = answer.Code, answer.Body.Len()
		}
		slices.Sort(spent)
		t.Logf("ZZ %s %d %d bytes: median %.1f min %.1f max %.1f of %d", path, status, size, spent[len(spent)/2], spent[0], spent[len(spent)-1], len(spent))
	}
}
