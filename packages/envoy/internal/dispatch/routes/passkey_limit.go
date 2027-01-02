package routes

import (
	"net/http"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

const (
	passkeyRequestsPerAddress = rate.Limit(1)
	passkeyAddressBurst       = 10
	passkeyAddresses          = 10000
	passkeyAddressIdle        = time.Duration(passkeyAddressBurst) * time.Second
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
			return false
		}
		bucket = &passkeyBucket{limiter: rate.NewLimiter(passkeyRequestsPerAddress, passkeyAddressBurst)}
		l.byAddress[address] = bucket
	}
	bucket.seen = now
	return bucket.limiter.AllowN(now, 1)
}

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

func (r *router) limitPasskeyRequests(limiter *passkeyLimiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		// The passkey routes answer anonymous callers, so the bound counts the address the
		// connection vouches for: a direct caller cannot move it with X-Forwarded-For.
		if !limiter.allow(auth.ConnectionAddress(req, r.ctx.trustedProxies), r.now()) {
			w.Header().Set("Retry-After", "1")
			apirefusal.Write(w, req, apirefusal.V1, apicode.PasskeyRateLimited, "too many passkey requests: try again in a moment")
			return
		}
		next(w, req)
	}
}
