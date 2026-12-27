package push

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/push/pushstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestASendHasItsFullTimeOnTheSendersClock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		late, takes time.Duration
		sent        bool
	}{
		{"answered just in time", 0, requestTimeout - time.Microsecond, true},
		{"answered just in time after a claim that committed late", requestTimeout - time.Microsecond, requestTimeout - time.Microsecond, true},
		{"not answered in time", 0, requestTimeout, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newSenderTest(t)
			f.device(canonical, 0)
			f.pass()
			f.ask("Sent within its time?")
			f.reconcile()
			cfg := f.config()
			cfg.DB = storetest.Traced(t, f.db, &lateClaimReply{clock: f.clock, by: row.late}, nil)
			base := cfg.Client.Transport
			cfg.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				f.clock.Advance(row.takes)
				if err := req.Context().Err(); err != nil {
					return nil, err
				}
				return base.RoundTrip(req)
			})}
			_, err := NewSender(cfg).sendDue(f.ctx, f.waiting)
			checkTest(t, err)
			var sent, failed bool
			var attempts int
			checkTest(t, f.db.QueryRow(f.ctx, `
				select d.sent_at is not null, d.attempts, s.last_failure_at is not null
				from push_deliveries d join push_subscriptions s on s.endpoint = d.endpoint and s.login = d.login`).Scan(&sent, &attempts, &failed))
			wantAttempts := 1
			if row.sent {
				wantAttempts = 0
			}
			if sent != row.sent || failed == row.sent || attempts != wantAttempts {
				t.Fatalf("after the send: sent=%t, failure recorded=%t, attempts=%d; want sent=%t, failure recorded=%t, attempts=%d",
					sent, failed, attempts, row.sent, !row.sent, wantAttempts)
			}
		})
	}
}

func TestASendWhoseDeviceRegistersAgainLeavesTheNewRegistrationItsPush(t *testing.T) {
	t.Parallel()
	rekeyed := func(newKey, newAuth bool) func(*senderTest, pushstore.Subscription) pushstore.Subscription {
		return func(f *senderTest, device pushstore.Subscription) pushstore.Subscription {
			again := f.service.Rekey(f.t, device.Endpoint, newKey, newAuth)
			device.P256dh, device.Auth = base64.RawURLEncoding.EncodeToString(again.P256dh), base64.RawURLEncoding.EncodeToString(again.Auth)
			return device
		}
	}
	for _, again := range []struct {
		name     string
		register func(*senderTest, pushstore.Subscription) pushstore.Subscription
		readsOld bool
	}{
		{"in a newer session", func(_ *senderTest, device pushstore.Subscription) pushstore.Subscription {
			device.SessionGeneration++
			return device
		}, true},
		{"with a new public key", rekeyed(true, false), false},
		{"with a new auth secret", rekeyed(false, true), false},
	} {
		for _, status := range []int{http.StatusCreated, http.StatusGone, http.StatusBadRequest, http.StatusServiceUnavailable} {
			t.Run(fmt.Sprintf("%s, the old send answered %d", again.name, status), func(t *testing.T) {
				t.Parallel()
				f := newSenderTest(t)
				device := f.device(canonical, 0)
				f.pass()
				f.ask("Registered again during the send?")
				f.reconcile()
				f.service.SetStatus(status)
				cfg := f.config()
				base := cfg.Client.Transport
				var registered pushstore.Subscription
				cfg.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					response, err := base.RoundTrip(req)
					registered = again.register(f, device)
					f.put(registered)
					return response, err
				})}
				_, err := NewSender(cfg).sendDue(f.ctx, f.waiting)
				checkTest(t, err)
				f.requests(1)
				delivered := status == http.StatusCreated && again.readsOld
				var sent, stamped bool
				var attempts int
				checkTest(t, f.db.QueryRow(f.ctx, `
					select d.sent_at is not null, d.attempts, s.last_success_at is not null or s.last_failure_at is not null
					from push_deliveries d join push_subscriptions s on s.endpoint = d.endpoint and s.login = d.login
					where s.p256dh = $1 and s.auth = $2 and s.session_generation = $3`, registered.P256dh, registered.Auth, registered.SessionGeneration).
					Scan(&sent, &attempts, &stamped))
				if sent != delivered || attempts != 0 || stamped {
					t.Fatalf("after the old send: sent=%t, attempts=%d, times written on the new registration=%t; want %t, 0, false", sent, attempts, stamped, delivered)
				}
				f.service.SetStatus(http.StatusCreated)
				f.clock.Advance(claimLapse - time.Microsecond)
				f.send()
				f.requests(1)
				f.clock.Advance(time.Microsecond)
				f.send()
				if delivered {
					f.requests(1)
				} else {
					f.requests(2)
				}
			})
		}
	}
}
