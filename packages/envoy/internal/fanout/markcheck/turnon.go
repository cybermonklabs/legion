//go:build natslive

package markcheck

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/topology"
)

// turnOnFillTenths is the share, in tenths, of a mark bucket's byte limit its need may take, which
// the turn-on read's store-room check holds each bucket to.
const turnOnFillTenths = 7

// turnOnLimits are the byte limits of envoy_session_marks, envoy_session_ends and envoy_fanout that
// give p's population, with owners owners over partitions partitions, the room the turn-on read
// asks of each: its need (topology.SessionMarksNeedBytes, SessionEndsNeedBytes and
// FanoutMarkTermsBytes) over seven tenths, rounded up, for RigOptions' MarksMaxBytes,
// EndsMaxBytes and FanoutMaxBytes.
func turnOnLimits(p turnon.Population, owners uint64, partitions uint32) (marks, ends, fanout int64) {
	over := func(need uint64) int64 { return int64((need*10 + turnOnFillTenths - 1) / turnOnFillTenths) }
	return over(topology.SessionMarksNeedBytes(p.Live, p.StartsPerMinute)),
		over(topology.SessionEndsNeedBytes(p.Live, p.StartsPerMinute, owners)),
		over(topology.FanoutMarkTermsBytes(p.Live, p.StartsPerMinute, owners, partitions))
}

// StartRoleServices are n replicas of the role service's stand-in (fanouttest.NewRoleService), on
// members 0 to n-1, each reading as the rig's operator, until the test ends.
func (r *Rig) StartRoleServices(t *testing.T, n int) []*fanouttest.RoleService {
	t.Helper()
	if n < 1 || n > len(r.Servers) {
		t.Fatalf("%d role service replicas, want 1 to the rig's %d members", n, len(r.Servers))
	}
	out := make([]*fanouttest.RoleService, n)
	for member := range n {
		out[member] = fanouttest.NewRoleService(t, r.Rig, member, r.Ops)
	}
	return out
}

// OlderRoleService is the scrape handler of a role service replica of a release before the mark
// change: its registry serves fanouttest.RolesLegacyPathRoles and no
// fanouttest.RolesMarksReaderReady.
func OlderRoleService() http.Handler {
	registry := metrics.New()
	registry.NewGauge(fanouttest.RolesLegacyPathRoles, "The roles the role service holds on the legacy path.")
	return registry.Handler()
}
