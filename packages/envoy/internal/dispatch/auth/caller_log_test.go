package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A CallerLog full of callers lets a caller it does not hold through on each request without
// remembering it, and says so (remembered false), so a line that must reach a caller at most once
// a window is never written for it, while the previous-token line, which writes on due alone, is
// written on each request. A held caller stays limited, the log never holds more than its bound,
// and the sweep a window on makes room for the caller.
func TestACallerLogAtItsBoundRemembersNoNewCaller(t *testing.T) {
	var log CallerLog
	start := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	due := func(userAgent string, now time.Time) (bool, bool) {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		request.Header.Set("X-Forwarded-For", "203.0.113.7")
		request.Header.Set("User-Agent", userAgent)
		_, _, due, remembered := log.Due(request, now)
		return due, remembered
	}

	for caller := range callerLogBound {
		if due, remembered := due(fmt.Sprintf("agent/%d", caller), start); !due || !remembered {
			t.Fatalf("caller %d of %d: due %t, remembered %t, want both true", caller+1, callerLogBound, due, remembered)
		}
	}
	for request := range 3 {
		if due, remembered := due("one-past-the-bound", start.Add(time.Duration(request)*time.Minute)); !due || remembered {
			t.Errorf("request %d of a caller past the bound: due %t, remembered %t, want due and not remembered", request+1, due, remembered)
		}
	}
	if held := len(log.logged); held != callerLogBound {
		t.Errorf("the log holds %d callers, want its bound %d", held, callerLogBound)
	}
	if due, remembered := due("agent/0", start.Add(time.Minute)); due || !remembered {
		t.Errorf("a held caller within its window: due %t, remembered %t, want not due and remembered", due, remembered)
	}

	// A window on, the sweep clears every caller whose window has passed, which makes room.
	later := start.Add(callerLogWindow)
	if due, remembered := due("one-past-the-bound", later); !due || !remembered {
		t.Errorf("the caller past the bound a window on: due %t, remembered %t, want both true", due, remembered)
	}
	if due, remembered := due("one-past-the-bound", later.Add(time.Minute)); due || !remembered {
		t.Errorf("that caller again within its window: due %t, remembered %t, want not due and remembered", due, remembered)
	}
	if held := len(log.logged); held != 1 {
		t.Errorf("after the sweep the log holds %d callers, want the one let through since", held)
	}
}
