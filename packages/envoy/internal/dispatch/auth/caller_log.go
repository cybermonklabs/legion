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

type CallerLog struct {
	mu     sync.Mutex
	logged map[loggedCaller]time.Time
	swept  time.Time
}

type loggedCaller struct {
	address   string
	userAgent string
}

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
