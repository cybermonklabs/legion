package roleservice_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestWhatAReceiptAndARefusalEnd(t *testing.T) {
	for _, row := range []struct {
		what   string
		change func(s *scene, by *rolelease.Caller, ask *native.RoleReceiptRequest)
		want   string
		stays  bool
	}{
		{"the holder's", func(*scene, *rolelease.Caller, *native.RoleReceiptRequest) {}, "done", false},
		{"one for a copy that is gone", func(_ *scene, _ *rolelease.Caller, ask *native.RoleReceiptRequest) {
			ask.Copy = "0000000000000000000000000000000000000000000000000000000000000000"
		}, "done", true},
		{"one with another sequence", func(_ *scene, _ *rolelease.Caller, ask *native.RoleReceiptRequest) { ask.Seq++ }, "done", true},
		{"one for a copy that the caller may not see", func(s *scene, by *rolelease.Caller, _ *native.RoleReceiptRequest) {
			by.Projects = nil
			s.world.Private("ACME", rolelease.No)
		}, "done", true},
		{"one for a copy that nobody can judge", func(s *scene, by *rolelease.Caller, _ *native.RoleReceiptRequest) {
			by.Projects = nil
			s.world.Private("ACME", rolelease.Unknown)
		}, "unavailable", true},
		{"a former holder's", func(_ *scene, _ *rolelease.Caller, ask *native.RoleReceiptRequest) { ask.HolderEpoch-- }, "superseded", true},
		{"another session's", func(_ *scene, by *rolelease.Caller, _ *native.RoleReceiptRequest) { by.Session = sessionB }, "superseded", true},
		{"one after a loss of the leases", func(s *scene, _ *rolelease.Caller, _ *native.RoleReceiptRequest) { s.world.Leases.Lose() }, "claim_again", true},
		{"one for a role of a listener", func(s *scene, _ *rolelease.Caller, _ *native.RoleReceiptRequest) {
			s.world.Serve(roleservice.Groups{Rest: roleservice.Group{Side: roleservice.SideListener}})
			s.engine = s.world.Engine()
		}, "unavailable", true},
	} {
		for call, do := range map[string]func(s *scene, by rolelease.Caller, ask native.RoleReceiptRequest) native.RoleEndAnswer{
			"receipt": func(s *scene, by rolelease.Caller, ask native.RoleReceiptRequest) native.RoleEndAnswer {
				return s.engine.Receipt(t.Context(), by, ask)
			},
			"refusal": func(s *scene, by rolelease.Caller, ask native.RoleReceiptRequest) native.RoleEndAnswer {
				return s.engine.Refuse(t.Context(), by, native.RoleRefuseRequest{RoleReceiptRequest: ask, Reason: native.DeadLetterReason{Kind: "unreadable"}})
			},
		} {
			t.Run(row.what+", "+call, func(t *testing.T) {
				s := plainScene(t)
				by := agent(sessionA)
				s.holds(by)
				s.send(sender, "m-1", nil)
				s.read(by)
				ask := s.ref(by)
				row.change(s, &by, &ask)
				got := do(s, by, ask)
				if got.Result != row.want || (got.RetryAfterMs != 0) != (row.want == "unavailable") {
					t.Errorf("the %s = %+v, want %s", call, got, row.want)
				}
				if left := waiting(t, s); (left == 1) != row.stays {
					t.Errorf("%d copies are left", left)
				}
				if told := len(notices(s)); (told == 1) != (call == "refusal" && !row.stays) {
					t.Errorf("the sender got %d notices", told)
				}
			})
		}
	}
}

func TestALogOfARefusalHoldsNoTextOfTheHolder(t *testing.T) {
	for reason, want := range map[native.DeadLetterReason]string{
		{Kind: "the payload said hello"}:                                          "reason=other",
		{Kind: native.AgentInputRefused, Case: native.AgentInputRefusalMalformed}: "reason=" + native.AgentInputRefusalMalformed,
	} {
		s, a, log := plainScene(t), agent(sessionA), &bytes.Buffer{}
		s.holds(a)
		s.send(sender, "m-1", nil)
		s.read(a)
		engine := roleservice.New(s.world.Stores(), roleservice.Options{
			Now: s.world.Now, Logger: slog.New(slog.NewTextHandler(log, nil)), Signals: roleservice.NewSignals(metrics.New()),
		})
		got := engine.Refuse(t.Context(), a, native.RoleRefuseRequest{RoleReceiptRequest: s.ref(a), Reason: reason})
		if got.Result != native.RoleEndResultDone || !strings.Contains(log.String(), want) || strings.Contains(log.String(), "hello") {
			t.Errorf("a refusal for %+v hears %+v, and the log says %s", reason, got, log)
		}
	}
}
