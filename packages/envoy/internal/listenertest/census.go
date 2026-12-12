package listenertest

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The series of the listener's stream census a test reads (docs/architecture.md, "Delivery and
// traffic series"): its stored messages by family, its recipients by family and kind and their
// largest observation in the window, its reads of the consumer list, its uncounted total and its
// resets.
const (
	CensusStoredSeries        = "envoy_stream_messages_stored_total"
	CensusRecipientsSeries    = "envoy_stream_message_recipients"
	CensusRecipientsMaxSeries = "envoy_stream_message_recipients_max"
	CensusListReadsSeries     = "envoy_stream_census_list_reads_total"
	CensusUncountedSeries     = "envoy_stream_messages_uncounted_total"
	CensusResetsSeries        = "envoy_stream_census_resets_total"
)

// censusListInterval is how far ListReadNow moves the controlled clock: the default list interval,
// at least the interval of any listener a test starts.
const censusListInterval = 5 * time.Minute

// Call sends the listener one request on its loopback port with the shared /v1 bearer Options.Token
// named, a JSON body where body is not empty, within the shared wait, and answers its status and
// body.
func (l *Listener) Call(t testing.TB, method, path, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, l.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("listenertest: %s %s: %v", method, path, err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if l.token != "" {
		request.Header.Set("Authorization", "Bearer "+l.token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("listenertest: %s %s on %s: %v", method, path, l.URL, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("listenertest: %s %s on %s: read the answer: %v", method, path, l.URL, err)
	}
	return response.StatusCode, string(raw)
}

// Metrics is the listener's /metrics, which must answer 200.
func (l *Listener) Metrics(t testing.TB) string {
	t.Helper()
	status, body := l.Call(t, http.MethodGet, "/metrics", "")
	if status != http.StatusOK {
		t.Fatalf("listenertest: /metrics of %s answered %d: %s", l.URL, status, body)
	}
	return body
}

// Sample is the value of the sample line series, its name and labels, on the listener's /metrics,
// and whether it serves that line.
func (l *Listener) Sample(t testing.TB, series string) (float64, bool) {
	t.Helper()
	return SampleOf(t, l.Metrics(t), series)
}

// SampleOf is the value of the sample line series, its name and labels, in the exposition text
// body, and whether body holds that line.
func SampleOf(t testing.TB, body, series string) (float64, bool) {
	t.Helper()
	for line := range strings.Lines(body) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), series+" "); ok {
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("listenertest: the sample %q: %v", line, err)
			}
			return parsed, true
		}
	}
	return 0, false
}

// Stored is how many stored messages of family the listener's census has counted
// (envoy_stream_messages_stored_total).
func (l *Listener) Stored(t testing.TB, family string) int {
	t.Helper()
	value, _ := l.Sample(t, fmt.Sprintf("%s{family=%q}", CensusStoredSeries, family))
	return int(value)
}

// AwaitSample waits until the listener serves series, its name and labels, at want.
func (l *Listener) AwaitSample(t testing.TB, series string, want float64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener at %s to serve %s at %v", l.URL, series, want), func() (string, bool) {
		got, served := l.Sample(t, series)
		return fmt.Sprintf("%v (served: %t)", got, served), served && got == want
	})
}

// Killed kills the listener with SIGKILL and waits for its exit.
func (l *Listener) Killed(t testing.TB) {
	t.Helper()
	l.Signal(t, syscall.SIGKILL)
	testwait.Receive(t, "the killed listener at "+l.URL+" to exit", l.Exited)
}

// Stopped stops the listener with SIGTERM and waits for its exit.
func (l *Listener) Stopped(t testing.TB) {
	t.Helper()
	l.Signal(t, syscall.SIGTERM)
	testwait.Receive(t, "the listener at "+l.URL+" to exit at its SIGTERM", l.Exited)
}

// ListReadNow moves the listener's controlled clock a default list interval, which brings its
// census's next read of the consumer list due, and waits until the census has read the list and
// passed census-before-fetch after it, so what runs at that read is done. The listener is of the
// observation build, started with Options.Observe.
func (l *Listener) ListReadNow(t testing.TB) {
	t.Helper()
	reads, _ := l.Sample(t, CensusListReadsSeries)
	l.Control.Advance(t, censusListInterval)
	testwait.Until(t, "the census of the listener at "+l.URL+" to read the consumer list once its clock moved", func() (float64, bool) {
		got, _ := l.Sample(t, CensusListReadsSeries)
		return got, got > reads
	})
	after := l.Control.Seq(t)
	l.Control.Await(t, after, "the census of the listener at "+l.URL+" to pass census-before-fetch after its read of the consumer list", func(event Event) bool {
		return event.Kind == EventPassed && event.Barrier == BarrierCensusBeforeFetch
	})
}

// HeldAt arms a process-wide hold of barrier and waits until the listener waits there, and
// answers the hold and what the census reported at the barrier.
func (c *Control) HeldAt(t testing.TB, barrier string) (Hold, *CensusReport) {
	t.Helper()
	seq := c.Seq(t)
	hold := c.Arm(t, barrier, Selector{})
	return hold, c.AwaitReached(t, seq, hold).Census
}

// SettledAfter waits for the listener's next census-batch-settled report after seq, and answers
// its event.
func (c *Control) SettledAfter(t testing.TB, seq uint64) Event {
	t.Helper()
	event := c.Await(t, seq, "the listener's census to settle its batch", func(event Event) bool {
		return event.Kind == EventCensusBatchSettled
	})
	if event.Census == nil {
		t.Fatalf("listenertest: census-batch-settled carries no report: %+v", event)
	}
	return event
}

// AwaitHealthy waits until the listener answers 200 on /healthz: it has bound its durable and serves
// what its readiness waits for.
func (l *Listener) AwaitHealthy(t testing.TB) {
	t.Helper()
	testwait.Until(t, "the listener at "+l.URL+" to answer 200 on /healthz", func() (string, bool) {
		status, body := l.Call(t, http.MethodGet, "/healthz", "")
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
	})
}

// CensusCaughtUp waits until the census durable of stream, the notification stream, has
// acknowledged every message the stream holds, with nothing pending and nothing unacknowledged,
// and answers the stream's last sequence then: the frontier of a census that has nothing left to
// read.
func CensusCaughtUp(t testing.TB, stream jetstream.Stream) uint64 {
	t.Helper()
	var last uint64
	// reading is the last whole reading, which a failed read names beside its error: the wait reads
	// once more at its give-up moment, under testwait.Context, whose deadline is that moment, so
	// that read fails and a give-up would otherwise name its error and not where the census stood.
	reading := "none"
	failed := func(what string) string { return what + "; the last whole reading: " + reading }
	testwait.Until(t, "the census to acknowledge every message the stream holds", func() (string, bool) {
		ctx := testwait.Context(t)
		state, err := stream.Info(ctx)
		if err != nil {
			return failed(err.Error()), false
		}
		last = state.State.LastSeq
		durable, err := stream.Consumer(ctx, bus.CensusDurable)
		if err != nil {
			return failed(fmt.Sprintf("the stream's last sequence %d, the census durable: %v", last, err)), false
		}
		info, err := durable.Info(ctx)
		if err != nil {
			return failed(fmt.Sprintf("the stream's last sequence %d, the census durable's info: %v", last, err)), false
		}
		reading = fmt.Sprintf("the stream's last sequence %d, the durable's floor %d with %d pending and %d unacknowledged", last, info.AckFloor.Stream, info.NumPending, info.NumAckPending)
		return reading, info.AckFloor.Stream == last && info.NumPending == 0 && info.NumAckPending == 0
	})
	return last
}
