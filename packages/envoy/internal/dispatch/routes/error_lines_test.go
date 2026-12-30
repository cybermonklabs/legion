package routes

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/errorlines"
	"github.com/sjawhar/envoy/internal/logtest"
)

type failedSessionStore struct{ *memorySessionStore }

func (failedSessionStore) EnsureSession(context.Context, string) (int64, error) {
	return 0, errors.New("the session fixture failed")
}

func TestASignIn500UsesTheRequestErrorWriter(t *testing.T) {
	direct, queued := &logtest.Buffer{}, &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(direct, nil))
	request := devSignInRequest(t, devSignInOrigin+"/auth/_dev/signin")
	request = request.WithContext(errorlines.WithLogger(request.Context(), slog.New(slog.NewTextHandler(queued, nil))))
	router := newRouter(&AppContext{Sessions: failedSessionStore{}, apiDeps: core.Deps{}})
	response := httptest.NewRecorder()
	if router.issueSession(response, request, "alice@example.com", "", "") || response.Code != 500 {
		t.Fatalf("the failed session answered %d, want 500", response.Code)
	}
	if got := queued.String(); !strings.Contains(got, `level=ERROR msg="dispatch: ensure session generation failed" email=alice@example.com error="the session fixture failed"`) {
		t.Errorf("the ERROR writer lost the sign-in failure: %s", got)
	}
	if got := direct.String(); got != "" {
		t.Errorf("sign-in wrote its 500 cause directly: %s", got)
	}
}
