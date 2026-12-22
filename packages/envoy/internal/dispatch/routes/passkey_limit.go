package routes

import (
	"net/http"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// Each address has separate begin and finish budgets, so finishing a normal ceremony
// does not consume room for another begin.
const (
	passkeyRequestsPerAddress = rate.Limit(1)
	passkeyAddressBurst       = 10
	// At the memory cap a new address is served without being remembered. Idle, refilled
	// buckets are forgotten at most once per passkeyAddressIdle.
	passkeyAddresses   = 10000
	passkeyAddressIdle = time.Duration(passkeyAddressBurst) * time.Second
)

type passkeyLimiter struct {
	mu        sync.Mutex
	byAddress map[string]*passkeyBucket
	swept     time.Time
}

type passkeyBucket struct {
	limiter *rate.Limiter
	seen    time.Time
}

func newPasskeyLimiter() *passkeyLimiter {
	return &passkeyLimiter{byAddress: map[string]*passkeyBucket{}}
}

func (l *passkeyLimiter) allow(address string, now time.Time) bool {
	address = passkeyAddressKey(address)
	l.mu.Lock()
	defer l.mu.Unlock()
	bucket, found := l.byAddress[address]
	if !found {
		if len(l.byAddress) >= passkeyAddresses && now.Sub(l.swept) >= passkeyAddressIdle {
			l.forgetIdle(now)
			l.swept = now
		}
		if len(l.byAddress) >= passkeyAddresses {
			return true
		}
		bucket = &passkeyBucket{limiter: rate.NewLimiter(passkeyRequestsPerAddress, passkeyAddressBurst)}
		l.byAddress[address] = bucket
	}
	bucket.seen = now
	return bucket.limiter.AllowN(now, 1)
}

// passkeyAddressKey shares a bucket across one IPv6 /64, since a host commonly holds that whole
// range. IPv4-mapped IPv6 addresses share the IPv4 address's bucket.
func passkeyAddressKey(address string) string {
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

func (l *passkeyLimiter) forgetIdle(now time.Time) {
	for address, bucket := range l.byAddress {
		if now.Sub(bucket.seen) >= passkeyAddressIdle {
			delete(l.byAddress, address)
		}
	}
}

// limitPasskeyRequests uses the same resolved caller address as the access log and token checks.
func (r *router) limitPasskeyRequests(limiter *passkeyLimiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !limiter.allow(auth.ForwardedAddress(req), r.now()) {
			w.Header().Set("Retry-After", "1")
			writeCodeError(w, http.StatusTooManyRequests, "too many passkey requests: try again in a moment", "PASSKEY_RATE_LIMITED")
			return
		}
		next(w, req)
	}
}
