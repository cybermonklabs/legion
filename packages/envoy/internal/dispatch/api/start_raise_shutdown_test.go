package api

import (
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStartRaiseThatNeverSucceedsHoldsNoShutdown(t *testing.T) {
	t.Parallel()
	f := newVisibilityFieldsFixture(t)
	f.project(t, "AA")
	f.project(t, "PRIV")
	setVisibilityRevision(t, f.database, "AA", math.MaxInt64)
	before := storetest.VisibilityStateOf(t, f.database, "PRIV").Revision
	logs := &logtest.Recorder{}
	options := visibilityFieldsOptions(t, f.issuer, metrics.New())
	options.store = f.database
	options.logger = slog.New(logs)
	options.floorUnwaited = true
	handler, _, _, stop := newStoppableTestServer(t, options)

	testwait.Eventually(t, "the server's start raise to fail on AA, whose revision is at the bigint ceiling", func() bool {
		return slices.ContainsFunc(logs.Records(), func(record slog.Record) bool {
			return record.Level == slog.LevelError &&
				strings.HasPrefix(record.Message, "dispatch: the start raise of every project's visibility revision failed")
		})
	})

	refused := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/AA/access", nil, accessOwner)
	wantAccess(t, "the read of AA, whose raise never succeeds", refused, http.StatusServiceUnavailable, apicode.VisibilityNotReady)
	if retry := refused.Header().Get("Retry-After"); retry != strconv.Itoa(startRaiseRetryAfter) {
		t.Errorf("the read of AA answered Retry-After %q, want %d", retry, startRaiseRetryAfter)
	}

	target := "/api/v2/projects/PRIV/access/persons/" + accessFull
	keyed := newDispatchRequest(t, http.MethodPut, target, nil, accessOwner)
	keyed.Header.Set("Idempotency-Key", "a-start-raise-that-never-succeeds")
	for _, write := range []struct {
		name    string
		request *http.Request
	}{
		{"PRIV's write with an Idempotency-Key, while AA's raise fails", keyed},
		{"PRIV's write with none, while AA's raise fails", newDispatchRequest(t, http.MethodPut, target, nil, accessOwner)},
	} {
		if answer, ok := visibilityAnswerOf(t, write.name, awaitResponse(t, startResultRequest(handler, write.request))); ok {
			wantAbove(t, write.name, []visibilityFieldsAnswer{answer}, before, "PRIV's revision before the server started")
		}
	}

	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	if _, ok := testwait.Within(stopped, 30*time.Second); !ok {
		t.Fatal("the server's stop has not returned 30 seconds after it began, want it to end the start raise, which never succeeds")
	}
}
