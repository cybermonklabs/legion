//go:build natslive

package markcheck

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// markFamiliesPrivate is the listener's series of whether its interest view reaches no private mark
// family (cmd/listener's markFamiliesPrivateMetric).
const markFamiliesPrivate = "envoy_listener_mark_families_private"

// The rig starts cmd/listener against a member as its listener entry, admitted by the rig's callout
// with Cipher's listener grant into CLIENTS, and the listener's /metrics serves
// envoy_listener_mark_families_private, which reads 1 once its first mark-family pass found its
// view of the interests clean, and again after a restart; the listener of Dispatch's entry, started
// beside it on another member with no session consumer's call, serves 1 of its own view too.
func TestMarksVListenerRig(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	listener := r.StartListener(t, 0, ListenerOptions{})
	awaitSeries(t, listener, markFamiliesPrivate, 1)
	listener.Restart(t)
	awaitSeries(t, listener, markFamiliesPrivate, 1)
	dispatch := r.StartListener(t, 1, ListenerOptions{NoConsumerGrant: true})
	awaitSeries(t, dispatch, markFamiliesPrivate, 1)
}

// awaitSeries waits until l's /metrics serves the unlabelled series name at want.
func awaitSeries(t *testing.T, l *Listener, name string, want float64) {
	t.Helper()
	testwait.Until(t, l.options.MachineID+"'s /metrics to serve "+name+" "+strconv.FormatFloat(want, 'g', -1, 64), func() (string, bool) {
		response, err := http.Get(l.MetricsURL())
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			return response.Status, false
		}
		for line := range strings.Lines(string(body)) {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[0] == name {
				value, err := strconv.ParseFloat(fields[1], 64)
				return line, err == nil && value == want
			}
		}
		return "no sample of " + name, false
	})
}
