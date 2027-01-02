package service

import (
	"errors"
	"strconv"
	"sync/atomic"

	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/owner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/quietlimit"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

const (
	serversOfLog       = "log"
	serversOfMailboxes = "mailboxes"

	refusedHub   = "hub"
	refusedNoEnd = "no_end"
	refusedOther = "other"
)

type series struct {
	lost       *metrics.FixedCounter
	untaken    *metrics.FixedGauge
	silent     *metrics.FixedCounter
	refused    *metrics.FixedCounter
	hubRefused *metrics.FixedGauge
	unlisted   *metrics.FixedGauge
	quiet      *atomic.Int64
}

func newSeries(registry *metrics.Registry, quietSetting int) series {
	quiet := &atomic.Int64{}
	registry.NewOptionalGaugeFunc(quietlimit.Gauge, "Copies that the process may have open at once for quiet sessions, on the server of the mailboxes that it is connected to. Absent before the first connection.",
		func() (int64, bool) { limit := quiet.Load(); return limit, limit > 0 })
	registry.NewGauge(quietlimit.SettingGauge, "Copies for quiet sessions that the setting "+quietlimit.Setting+" allows open at once.").Set(int64(quietSetting))
	partition := metrics.Label{Name: "partition"}
	for slice := range native.FanoutSlices {
		partition.Values = append(partition.Values, strconv.Itoa(slice))
	}
	login := metrics.Label{Name: "login", Values: []string{natscred.FanoutUser, natscred.FanoutAnswerUser}}
	return series{
		lost: registry.NewFixedCounter("envoy_fanout_ownership_lost_total", "Claims on a slice that ended without a release, by reason.", partition, metrics.Label{Name: "reason", Values: []string{
			string(owner.AnotherProcess), string(owner.AnotherRevision), string(owner.NoOwner), string(owner.LivenessUnproven),
			string(owner.LivenessGone), string(owner.ProcessIdle), string(owner.NumberLowered),
		}}),
		untaken: registry.NewFixedGauge("envoy_fanout_slice_untaken", "1 while a slice stands free and the bucket refuses this process's tries to take it, or its owner key cannot be read.", partition),
		silent: registry.NewFixedCounter("envoy_fanout_silent_connections_total", "Connections that the program ended because their server answered no ping.",
			metrics.Label{Name: "servers", Values: []string{serversOfLog, serversOfMailboxes}}, metrics.Label{Name: "connection", Values: []string{useWrite, useRead, useAnswer}}),
		refused: registry.NewFixedCounter("envoy_fanout_openings_refused_total", "Tries to open the connections of a login that failed or that a check refused, by reason.",
			login, metrics.Label{Name: "reason", Values: []string{refusedHub, refusedNoEnd, refusedOther}}),
		hubRefused: registry.NewFixedGauge("envoy_fanout_hub_refused", "1 while the last try to open the connections of a login met a build of the NATS server that is not permitted.", login),
		unlisted: registry.NewFixedGauge("envoy_fanout_hub_unlisted", "1 while the newest connections to a set of servers met a build of the NATS server that is not listed with "+OldBlockGetFix+".",
			metrics.Label{Name: "servers", Values: []string{serversOfLog, serversOfMailboxes}}),
		quiet: quiet,
	}
}

func (s series) opened(user string, refusal error) {
	hub := 0.0
	switch {
	case refusal == nil:
	case errors.Is(refusal, natsversion.ErrHubNotFixed), errors.Is(refusal, natsversion.ErrHubUnread):
		hub = 1
		s.refused.Inc(user, refusedHub)
	case errors.Is(refusal, ErrNoEnd):
		s.refused.Inc(user, refusedNoEnd)
	default:
		s.refused.Inc(user, refusedOther)
	}
	s.hubRefused.Set(hub, user)
}
