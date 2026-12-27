//go:build unix

package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestSupervisorRetriesAcceptedCopyOnStandingClock(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("attempt-ended=%t", stop), func(t *testing.T) {
			r := newServerRig(t, "")
			clk := clocktest.New(time.Now().UTC())
			r.s.clock = clk
			r.s.recheckPeriod = time.Hour
			r.start(true)
			lease := rolelease.Lease{Generation: 1, Role: "INFRA.reviewer", Active: &rolelease.Active{Pair: rolelease.Pair{Generation: 1}, Side: rolelease.SideListener, Projects: map[string]rolelease.ProjectState{}}}
			key, err := lease.Key()
			if err != nil {
				t.Fatal(err)
			}
			body, err := rolelease.EncodeLease(lease)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.js.Publish("$KV."+rolelease.LeaseBucket+"."+key, body); err != nil {
				t.Fatal(err)
			}
			info, err := r.js.StreamInfo(native.MailboxStream)
			if err != nil {
				t.Fatal(err)
			}
			cfg := info.Config
			cfg.MaxBytes = 1
			if _, err := r.js.UpdateStream(&cfg); err != nil {
				t.Fatal(err)
			}
			conn, readSubject, authority := r.session()
			request := r.sendRequest(authority, "standing-clock-copy")
			encoded, err := native.EncodeRoleSendRequest(request)
			if err != nil {
				t.Fatal(err)
			}
			answer, err := conn.RequestWithContext(testnats.Context(t), strings.Replace(readSubject, ".read.", ".send.", 1), encoded)
			if err != nil {
				t.Fatal(err)
			}
			result, err := native.DecodeRoleSendAnswer(answer.Data)
			if err != nil || result.Outcome != "unavailable" {
				t.Fatalf("full-store reply=%+v %v", result, err)
			}
			clk.AwaitArmedAt(t, "the first attempt-owned retry", clk.Now().Add(time.Second))
			if stop {
				r.cancel()
				testwait.Eventually(t, "the supervisor to stop serving", func() bool { return !r.s.Ready() })
			}
			cfg.MaxBytes = 1048576
			if _, err := r.js.UpdateStream(&cfg); err != nil {
				t.Fatal(err)
			}
			clk.Advance(time.Second)
			if !stop {
				testwait.Eventually(t, "the original accepted copy to be stored without another RPC or minute pass", func() bool {
					info, err := r.js.StreamInfo(native.MailboxStream)
					return err == nil && info.State.Msgs == 1
				})
			} else {
				if err := r.admin.FlushWithContext(testnats.Context(t)); err != nil {
					t.Fatal(err)
				}
				info, err := r.js.StreamInfo(native.MailboxStream)
				if err != nil {
					t.Fatal(err)
				}
				if info.State.Msgs != 0 {
					t.Fatalf("negative control: ended attempt stored %d late copies", info.State.Msgs)
				}
			}
		})
	}
}
