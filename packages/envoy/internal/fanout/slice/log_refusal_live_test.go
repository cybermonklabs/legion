//go:build natslive && unix

package slice

import (
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

const refusalReachesWithin = 30 * time.Second

func reopenings(logs *logtest.Recorder, slice int) []error {
	var reasons []error
	for _, record := range logs.Records() {
		if record.Message != "fanout: a slice's log reader is opened again" {
			continue
		}
		of, reason := int64(-1), error(nil)
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "slice":
				of = attr.Value.Int64()
			case "error":
				reason, _ = attr.Value.Any().(error)
			}
			return true
		})
		if of == int64(slice) {
			reasons = append(reasons, reason)
		}
	}
	return reasons
}

func TestARefusedPullOfItsLogReaderReachesTheSlice(t *testing.T) {
	// Not parallel: it captures the process's default logger (logtest.SetDefault).
	pull := "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + topology.FanoutLogReaderName(rigSlice)
	rig := newRigWith(t, fmt.Sprintf("authorization { users: [{user: admin, password: admin}, {user: slice, password: slice, permissions: {publish: {deny: [%q, %q]}}}] }\nno_auth_user: admin\n", pull, "$JS.API.CONSUMER.RESET."+bus.Stream+"."+topology.FanoutLogReaderName(rigSlice)))
	rig.begun()
	refused := testnats.Connect(t, rig.cluster.URL(), nats.UserInfo("slice", "slice"))
	t.Cleanup(refused.Close)
	refusedLog, _ := streams(t, refused)
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	run := rig.runner(rig.take("first"), func(_ *Config, d *Dependencies) {
		d.Log, d.LogDial = refusedLog, bus.DialWith(rig.cluster.URL(), nats.UserInfo("slice", "slice"))
	})
	run.begin()
	var heard []error
	if !testwait.Holds(refusalReachesWithin, testwait.Poll, func() bool {
		heard = reopenings(logs, rig.slice)
		return len(heard) > 0
	}) {
		t.Fatalf("no denial reached the slice within %s: its log reader was never opened again while the server refuses %s", refusalReachesWithin, pull)
	}
	if !errors.Is(heard[0], nats.ErrPermissionViolation) {
		t.Fatalf("the slice opened its log reader again after %v, want the refusal of %s", heard[0], pull)
	}
	if subject, named := bus.RefusedPublishSubject(heard[0]); !named || subject != pull {
		t.Fatalf("the slice heard the refusal %v, want the refusal of %s", heard[0], pull)
	}
}
