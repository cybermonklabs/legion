package auth

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	callerLogWindow  = 10 * time.Minute
	callerFieldBytes = 256
	callerLogBound   = 10_000
)

// CallerLog limits a warning that a caller's requests can repeat to one line per caller every
// callerLogWindow, as the previous-token line is limited (MatchesSharedAgentToken): a
// caller is a request's address (ForwardedAddress) and User-Agent. It remembers at most
// callerLogBound callers, and clears the callers whose window has passed once a window, so
// it holds only the callers of the last two windows however many come and go. Its user gives it
// the time (Due), so a user that runs on a clock of its own reads that clock. Its zero value is
// ready to use, and it must not be copied after its first use.
type CallerLog struct {
	mu     sync.Mutex
	logged map[loggedCaller]time.Time
	swept  time.Time
}

type loggedCaller struct {
	address   string
	userAgent string
}

// Due reports whether r's caller is due a line at now: it is unless the log let it through less
// than callerLogWindow before now. A caller that is due is let through, remembered at now
// so that it is not due again within the window, unless the log already holds callerLogBound
// other callers: then it is due on each request until a sweep makes room. remembered reports
// whether the log holds the caller once Due returns, so a user whose line must reach a caller at
// most once a window writes it only where due and remembered are both true. address and userAgent
// are the caller as the log keys it, its address (ForwardedAddress) and its User-Agent each cut to
// callerFieldBytes, for a line that names them.
func (l *CallerLog) Due(r *http.Request, now time.Time) (address, userAgent string, due, remembered bool) {
	caller := loggedCaller{
		address:   clipCallerField(ForwardedAddress(r)),
		userAgent: clipCallerField(r.UserAgent()),
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	last, seen := l.logged[caller]
	if seen && now.Sub(last) < callerLogWindow {
		return caller.address, caller.userAgent, false, true
	}
	swept := now.Sub(l.swept) >= callerLogWindow
	if swept {
		for logged, at := range l.logged {
			if now.Sub(at) >= callerLogWindow {
				delete(l.logged, logged)
			}
		}
		l.swept = now
	}
	if held := seen && !swept; held || len(l.logged) < callerLogBound {
		if l.logged == nil {
			l.logged = map[loggedCaller]time.Time{}
		}
		l.logged[loggedCaller{
			address:   strings.Clone(caller.address),
			userAgent: strings.Clone(caller.userAgent),
		}] = now
		return caller.address, caller.userAgent, true, true
	}
	return caller.address, caller.userAgent, true, false
}

func clipCallerField(field string) string {
	if len(field) <= callerFieldBytes {
		return field
	}
	return strings.ToValidUTF8(field[:callerFieldBytes], "")
}
