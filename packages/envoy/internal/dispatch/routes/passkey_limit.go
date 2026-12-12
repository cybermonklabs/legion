package routes

import (
	"net/http"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// The begins take no credential and write no row. This per-process bound limits one client's
// flood without giving strangers on other addresses a way to refuse a person's begins.
const (
	passkeyBeginsPerAddress  = rate.Limit(1)
	passkeyBeginAddressBurst = 10
	// At the memory cap a new address is served without being remembered. Idle, refilled
	// buckets are forgotten at most once per passkeyBeginIdle, keeping each begin bounded too.
	passkeyBeginAddresses = 10000
	passkeyBeginIdle      = time.Duration(passkeyBeginAddressBurst) * time.Second
)

type passkeyBeginLimiter struct {
	mu        sync.Mutex
	byAddress map[string]*passkeyBeginBucket
	swept     time.Time
}

type passkeyBeginBucket struct {
	limiter *rate.Limiter
	seen    time.Time
}

func newPasskeyBeginLimiter() *passkeyBeginLimiter {
	return &passkeyBeginLimiter{byAddress: map[string]*passkeyBeginBucket{}}
}

func (l *passkeyBeginLimiter) allow(address string, now time.Time) bool {
	address = passkeyBeginKey(address)
	l.mu.Lock()
	defer l.mu.Unlock()
	bucket, found := l.byAddress[address]
	if !found {
		if len(l.byAddress) >= passkeyBeginAddresses && now.Sub(l.swept) >= passkeyBeginIdle {
			l.forgetIdle(now)
			l.swept = now
		}
		if len(l.byAddress) >= passkeyBeginAddresses {
			return true
		}
		bucket = &passkeyBeginBucket{limiter: rate.NewLimiter(passkeyBeginsPerAddress, passkeyBeginAddressBurst)}
		l.byAddress[address] = bucket
	}
	bucket.seen = now
	return bucket.limiter.AllowN(now, 1)
}

// passkeyBeginKey shares a bucket across one IPv6 /64, since a host commonly holds that whole
// range. IPv4-mapped IPv6 addresses share the IPv4 address's bucket.
func passkeyBeginKey(address string) string {
	addr, err := netip.ParseAddr(address)
	if err != nil {
		return address
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is4() {
		return addr.String()
	}
	network, _ := addr.Prefix(64)
	return network.String()
}

func (l *passkeyBeginLimiter) forgetIdle(now time.Time) {
	for address, bucket := range l.byAddress {
		if now.Sub(bucket.seen) >= passkeyBeginIdle {
			delete(l.byAddress, address)
		}
	}
}

// limitPasskeyBegins reads the caller address the outer router already resolved, so the access
// log, token checks and ceremony bound all judge the same address and trusted-proxy header.
func (r *router) limitPasskeyBegins(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !r.passkeyBegins.allow(auth.ForwardedAddress(req), r.now()) {
			w.Header().Set("Retry-After", "1")
			writeCodeError(w, http.StatusTooManyRequests, "too many passkey ceremonies begun: try again in a moment", "PASSKEY_RATE_LIMITED")
			return
		}
		next(w, req)
	}
}
