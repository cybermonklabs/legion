package delivery

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// The choosing of the pull requests whose files a pass reads is bound to windowFileChooseTimeout,
// so a pass ends by its deadline plus windowFileChooseTimeout plus windowFileReadsLeast, before the
// next pass is due, and a choosing the bound cuts says so in a WARN line. Here the repository's
// read takes 238 s, the choosing takes 30 s on the reconcile's clock, #7 lists 30 pages of 1.7 s
// (51 s, cut by its own 40 s bound) and #8 lists at once. With the bound, the choosing is cut at 10 s
// and the pass ends at 268 s; without it (Review11175Deep's control, run
// 20261220T152831Z-ba9ecabcdb1c-7848), the pass reads #7 for 40 s and ends at 308 s, past
// 4 min + 10 s + 45 s.
func TestTheChoosingBoundKeepsThePassInsideItsInterval(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets"}, 8, 0, 7)
	clock := r.clock.(*clocktest.Fake)
	var logs bytes.Buffer
	r.logger = slog.New(slog.NewTextHandler(&logs, nil))
	r.ci = windowPerHeadCI{clock: clock, per: 119 * time.Second}
	r.fileChoosing = func() { clock.Advance(30 * time.Second) }
	g.mu.Lock()
	g.slowFiles = func(number int) {
		if number == 7 {
			clock.Advance(1700 * time.Millisecond)
		}
	}
	g.mu.Unlock()
	begin := clock.Now()
	passErr := r.Pass(t.Context())
	took := clock.Now().Sub(begin)
	if passErr != nil {
		t.Fatalf("the pass whose choosing ran out of its time failed: %v; want the cut choosing to be no failure", passErr)
	}
	if longest := windowPassTimeout + windowFileChooseTimeout + windowFileReadsLeast; took > longest {
		t.Fatalf("the pass took %s on the reconcile's clock; want at most %s, the pass's deadline, the choosing's bound and the file reads' least time", took, longest)
	}
	if !strings.Contains(logs.String(), "the choosing of the file reads ran out of its time") || !strings.Contains(logs.String(), "acme/widgets") {
		t.Fatalf("no WARN names the repository whose choosing the bound cut; logs:\n%s", logs.String())
	}
}
