package podview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

func askedForm(request *http.Request) (url.Values, error) {
	body, err := request.GetBody()
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil {
		return nil, err
	}
	return url.ParseQuery(string(raw))
}

func vectorAnswer(request *http.Request, result []map[string]any) (*http.Response, error) {
	body, err := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(body))), Request: request}, nil
}

type askedQuery struct {
	query string
	at    float64
}

func askingClient(fails func(query string) bool) (*http.Client, func() []askedQuery) {
	var (
		mu    sync.Mutex
		asked []askedQuery
	)
	client := &http.Client{Transport: roundtrip.Func(func(request *http.Request) (*http.Response, error) {
		form, err := askedForm(request)
		if err != nil {
			return nil, err
		}
		at, _ := strconv.ParseFloat(form.Get("time"), 64)
		mu.Lock()
		asked = append(asked, askedQuery{query: form.Get("query"), at: at})
		mu.Unlock()
		if fails != nil && fails(form.Get("query")) {
			return &http.Response{StatusCode: http.StatusInternalServerError, Status: "500 Internal Server Error",
				Header: http.Header{}, Body: io.NopCloser(strings.NewReader("unavailable")), Request: request}, nil
		}
		return http.DefaultTransport.RoundTrip(request)
	})}
	return client, func() []askedQuery {
		mu.Lock()
		defer mu.Unlock()
		return append([]askedQuery(nil), asked...)
	}
}

func claim(pod, name string) map[string]string {
	labels := located(pod)
	labels["persistentvolumeclaim_name"] = name
	return labels
}

func claimOf(pod string) map[string]string { return claim(pod, "work-"+pod) }

func guestOf(pod, uid string) map[string]string {
	labels := located(pod)
	labels["uid"] = uid
	return labels
}

func running(pod string, uids ...string) []map[string]any {
	samples := make([]map[string]any, 0, len(uids))
	for _, uid := range uids {
		samples = append(samples, sample(stated(pod, map[string]string{"phase": "Running", "uid": uid}), "1"))
	}
	return samples
}

func readGuestDisks(t *testing.T, answers map[string][]map[string]any, client *http.Client, now time.Time, pods ...string) []Reading {
	t.Helper()
	prometheus := fakePrometheus(t, answers, nil)
	t.Cleanup(prometheus.Close)
	reader := New(context.Background(), Config{Project: "example-project", Locations: exampleLocations, DiskVolume: "work",
		GuestDiskUsed: "example_guest_used", GuestDiskTotal: "example_guest_total", MonitoringAPI: prometheus.URL},
		client, func() time.Time { return now }, nil)
	sessions := make([]Session, 0, len(pods))
	for _, pod := range pods {
		sessions = append(sessions, boundSession("session-of-"+pod, pod))
	}
	readings, err := reader.Read(context.Background(), sessions)
	if err != nil {
		t.Fatal(err)
	}
	return readings
}

// The guest's reading is the use, and its total the limit, of a claim the kubelet reads as 0. A
// claim the kubelet measures keeps the kubelet's figures beside a guest reading, and a guest
// reading of a pod with no such claim, or a reading that is not a number, gives no figure.
func TestTheGuestsReadingIsTheUseOfARawBlockClaimAlone(t *testing.T) {
	t.Parallel()
	const block, unread, filesystem, unclaimed = "agent-session-block", "agent-session-unread", "agent-session-filesystem", "agent-session-unclaimed"
	answers := map[string][]map[string]any{
		"kube_pod_status_phase": slices.Concat(running(block, "uid-block"), running(unread, "uid-unread"),
			running(filesystem, "uid-filesystem"), running(unclaimed, "uid-unclaimed")),
		"example_guest_used": {sample(guestOf(block, "uid-block"), "599097344"), sample(guestOf(unread, "uid-unread"), "NaN"),
			sample(guestOf(filesystem, "uid-filesystem"), "10"), sample(guestOf(unclaimed, "uid-unclaimed"), "5")},
		"example_guest_total": {sample(guestOf(block, "uid-block"), "52521566208"), sample(guestOf(unread, "uid-unread"), "52521566208"),
			sample(guestOf(filesystem, "uid-filesystem"), "111"), sample(guestOf(unclaimed, "uid-unclaimed"), "6")},
		"pod_volume_used_bytes": {sample(claimOf(block), "0"), sample(claimOf(unread), "0"), sample(claimOf(filesystem), "26402816")},
		"pod_volume_total_bytes": {sample(claimOf(block), "53687091200"), sample(claimOf(unread), "53687091200"),
			sample(claimOf(filesystem), "52521566208")},
	}
	readings := readGuestDisks(t, answers, http.DefaultClient, time.Now(), block, unread, filesystem, unclaimed)
	want := []struct {
		used, limit any
		why         string
	}{
		{599097344.0, 52521566208.0, "the guest's reading"},
		{"none", 53687091200.0, "no use of the claim's size: the guest's reading is not a number, and the kubelet's 0 is none"},
		{26402816.0, 52521566208.0, "the kubelet's figures, which measure a filesystem claim"},
		{"none", "none", "no figures: the pod has no work claim"},
	}
	for index, reading := range readings {
		if used, limit := figure(reading.DiskBytes), figure(reading.DiskLimit); used != want[index].used || limit != want[index].limit {
			t.Errorf("%s's disk = %v of %v, want %v of %v, %s", reading.Pod, used, limit, want[index].used, want[index].limit, want[index].why)
		}
	}
}

// A pod replaced under its name has its predecessor's guest readings beside its own for minutes,
// and kube-state-metrics can name both uids. Only readings of the pod's one uid count.
func TestAGuestReadingCountsOnlyForThePodsOneUID(t *testing.T) {
	t.Parallel()
	const replaced, overlapping, both, repeated = "agent-session-replaced", "agent-session-overlapping", "agent-session-both", "agent-session-repeated"
	answers := map[string][]map[string]any{
		"kube_pod_status_phase": slices.Concat(running(replaced, "uid-new"), running(overlapping, "uid-old", "uid-new"),
			running(both, "uid-new"), running(repeated, "uid-new", "uid-new")),
		"example_guest_used": {sample(guestOf(replaced, "uid-old"), "1"), sample(guestOf(overlapping, "uid-old"), "1"),
			sample(guestOf(overlapping, "uid-new"), "2"), sample(guestOf(both, "uid-old"), "1"), sample(guestOf(both, "uid-new"), "2"),
			sample(guestOf(repeated, "uid-new"), "3")},
		"pod_volume_used_bytes": {sample(claimOf(replaced), "0"), sample(claimOf(overlapping), "0"), sample(claimOf(both), "0"),
			sample(claimOf(repeated), "0")},
		"pod_volume_total_bytes": {sample(claimOf(replaced), "100"), sample(claimOf(overlapping), "100"), sample(claimOf(both), "100"),
			sample(claimOf(repeated), "100")},
	}
	readings := readGuestDisks(t, answers, http.DefaultClient, time.Now(), replaced, overlapping, both, repeated)
	want := []struct {
		used any
		why  string
	}{
		{"none", "the only reading is its predecessor's"},
		{"none", "kube-state-metrics names two uids, so neither reading is known to be the pod's"},
		{2.0, "the reading of its uid, not its predecessor's"},
		{3.0, "kube-state-metrics names one uid twice, which is still one uid"},
	}
	for index, reading := range readings {
		if used := figure(reading.DiskBytes); used != want[index].used {
			t.Errorf("%s's disk use = %v, want %v: %s", reading.Pod, used, want[index].used, want[index].why)
		}
	}
}

// The guest's readings are read at the last whole minute, where Managed Service for Prometheus
// does not interpolate a log-based distribution's _sum, by pod and uid: each minute's _sum over
// its _count, where it counts a line, and the latest of those in the five minutes to it, as the
// kubelet's figures are its latest; the other series at the read's own time.
func TestTheGuestIsReadByUIDAtAWholeMinute(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 9, 35, 27, 500_000_000, time.UTC)
	client, asked := askingClient(nil)
	readGuestDisks(t, map[string][]map[string]any{
		"kube_pod_status_phase":  running(podA, "uid-a"),
		"example_guest_used":     {sample(guestOf(podA, "uid-a"), "1")},
		"pod_volume_used_bytes":  {sample(claimOf(podA), "0")},
		"pod_volume_total_bytes": {sample(claimOf(podA), "100")},
	}, client, now, podA)
	held := `{pod_name=~"agent-session-a",project_id="example-project",cluster_name="example-cluster",namespace_name="example-sessions"}`
	minute := func(metric string) string {
		return `sum by (project_id, cluster_name, namespace_name, pod_name, uid) (sum_over_time(` + metric + held + `[59s]))`
	}
	latest := func(metric string) string {
		return `last_over_time((` + minute(metric+"_sum") + ` / (` + minute(metric+"_count") + ` > 0))[4m59s:1m])`
	}
	guest := map[string]bool{latest("example_guest_used"): false, latest("example_guest_total"): false}
	wholeMinute, own := float64(now.Truncate(time.Minute).Unix()), float64(now.UnixMilli())/1000
	for _, query := range asked() {
		_, isGuest := guest[query.query]
		switch {
		case isGuest && query.at == wholeMinute:
			guest[query.query] = true
		case isGuest:
			t.Errorf("the guest read %q at %v, want %v", query.query, query.at, wholeMinute)
		case query.at != own:
			t.Errorf("the read %q at %v, want the read's own time %v", query.query, query.at, own)
		}
	}
	for query, seen := range guest {
		if !seen {
			t.Errorf("the reads asked %v, want among them %s", asked(), query)
		}
	}
}

// A failed guest read leaves the pod's row and its other figures: the disk use is not measured
// without the guest's used bytes, and the limit is the claim's size without its total. A failed
// read of either kubelet disk series still fails the read.
func TestAFailedGuestReadLeavesThePodsOtherFigures(t *testing.T) {
	t.Parallel()
	answers := map[string][]map[string]any{
		"kube_pod_status_phase":  running(podA, "uid-a"),
		"memory_used_bytes":      {sample(located(podA), "1024")},
		"example_guest_used":     {sample(guestOf(podA, "uid-a"), "599097344")},
		"example_guest_total":    {sample(guestOf(podA, "uid-a"), "52521566208")},
		"pod_volume_used_bytes":  {sample(claimOf(podA), "0")},
		"pod_volume_total_bytes": {sample(claimOf(podA), "53687091200")},
	}
	for _, c := range []struct {
		failing     string
		disk, limit any
	}{
		{"example_guest_", "none", 53687091200.0},
		{"example_guest_used", "none", 53687091200.0},
		{"example_guest_total", 599097344.0, 53687091200.0},
	} {
		client, _ := askingClient(func(query string) bool { return strings.Contains(query, c.failing) })
		a := readGuestDisks(t, answers, client, time.Now(), podA)[0]
		if a.State != StateRunning || a.MemoryBytes == nil || figure(a.DiskBytes) != c.disk || figure(a.DiskLimit) != c.limit {
			t.Errorf("with %s failing, a = %+v, want it running with its memory, and %v of %v", c.failing, a, c.disk, c.limit)
		}
	}

	var calls atomic.Int32
	prometheus := fakePrometheus(t, answers, &calls)
	defer prometheus.Close()
	for _, kubelet := range []string{"pod_volume_used_bytes", "pod_volume_total_bytes"} {
		failing, _ := askingClient(func(query string) bool { return strings.Contains(query, kubelet) })
		reader := New(context.Background(), Config{Project: "example-project", Locations: exampleLocations, DiskVolume: "work",
			GuestDiskUsed: "example_guest_used", MonitoringAPI: prometheus.URL}, failing, time.Now, nil)
		if _, err := reader.Read(context.Background(), []Session{boundSession("session-a", podA)}); err == nil {
			t.Errorf("a read whose %s query failed succeeded, want its error", kubelet)
		}
	}
}

// A guest read that fails, or that answers too late for a pod that needs it, is logged once with
// the place it read; one no pod needed is not.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault).
func TestAnUnansweredGuestReadIsLogged(t *testing.T) {
	answers := map[string][]map[string]any{
		"kube_pod_status_phase":  running(podA, "uid-a"),
		"example_guest_used":     {sample(guestOf(podA, "uid-a"), "599097344")},
		"pod_volume_used_bytes":  {sample(claimOf(podA), "0")},
		"pod_volume_total_bytes": {sample(claimOf(podA), "53687091200")},
	}
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	client, _ := askingClient(func(query string) bool { return strings.Contains(query, "example_guest_used") })
	readGuestDisks(t, answers, client, time.Now(), podA)
	if lines := logged.Lines("an optional pod series read failed"); strings.Count(lines, "\n") != 1 ||
		!strings.Contains(lines, "example_guest_used") || !strings.Contains(lines, "namespace="+exampleLocations[0].Namespace) {
		t.Errorf("the log after a failed guest read = %q, want one line naming the query and its namespace", logged.String())
	}

	synctest.Test(t, func(t *testing.T) {
		var stalled logtest.Buffer
		logtest.SetDefault(t, slog.NewTextHandler(&stalled, nil))
		stalling := &http.Client{Transport: roundtrip.Func(func(request *http.Request) (*http.Response, error) {
			form, err := askedForm(request)
			if err != nil {
				return nil, err
			}
			query := form.Get("query")
			if strings.Contains(query, "example_guest_used") {
				<-request.Context().Done()
				return nil, request.Context().Err()
			}
			return vectorAnswer(request, answerTo(answers, query))
		})}
		reader := New(t.Context(), Config{Project: "example-project", Locations: exampleLocations, DiskVolume: "work",
			GuestDiskUsed: "example_guest_used", MonitoringAPI: "https://monitoring.example"}, stalling, time.Now, nil)
		if _, err := reader.Read(t.Context(), []Session{boundSession("session-a", podA)}); err != nil {
			t.Fatal(err)
		}
		if lines := stalled.Lines("did not answer in time"); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "unanswered=1") {
			t.Errorf("the log after a guest read that never answered = %q, want one line saying one read did not answer", stalled.String())
		}
		if lines := stalled.Lines("an optional pod series read failed"); lines != "" {
			t.Errorf("the log after a guest read that never answered = %q, want no failure line for the read cut at its bound", lines)
		}
	})
}

// The read waits for a guest read only while a pod can use it, and keeps a guest answer only where
// it came by the guest read's own bound, counted from the read's start, whenever the other reads
// end and whether or not the transport heeds that bound; the pod's other figures stay. A caller
// that gives up still ends the whole read.
func TestASlowGuestReadHoldsTheReadOnlyWhileAPodNeedsIt(t *testing.T) {
	t.Parallel()
	const stall = time.Duration(-1)
	bound := 10 * time.Second
	for _, c := range []struct {
		name                string
		required, guest     time.Duration
		slowClock           time.Duration
		used                []string
		noUID, total, empty bool
		giveUp              bool
		took                time.Duration
		runs                int
		disk, limit         any
	}{
		{name: "raw block, guest heeds its bound", guest: stall, used: []string{"0"}, took: bound, disk: "none", limit: 100.0},
		{name: "raw block, guest answers after its bound and ignores it", guest: 12 * time.Second, used: []string{"0"}, took: bound, disk: "none", limit: 100.0},
		{name: "raw block, guest answers inside its bound", guest: 9 * time.Second, used: []string{"0"}, took: 9 * time.Second, disk: 30.0, limit: 100.0},
		{name: "other reads end after the bound, guest answered before it", required: 12 * time.Second, guest: time.Second, used: []string{"0"}, took: 12 * time.Second, disk: 30.0, limit: 100.0, runs: 32},
		{name: "other reads end after the bound, guest answered at it", required: 12 * time.Second, guest: bound, used: []string{"0"}, took: 12 * time.Second, disk: "none", limit: 100.0},
		{name: "other reads end after the bound, guest answered after it", required: 12 * time.Second, guest: 11 * time.Second, used: []string{"0"}, took: 12 * time.Second, disk: "none", limit: 100.0},
		{name: "filesystem claim", guest: stall, used: []string{"10"}, took: 0, disk: 10.0, limit: 100.0},
		{name: "no uid", guest: stall, used: []string{"0"}, noUID: true, took: 0, disk: "none", limit: 100.0},
		{name: "capacity alone", guest: stall, used: []string{""}, took: 0, disk: "none", limit: 100.0},
		{name: "two claims of the volume", guest: stall, used: []string{"0", "0"}, took: 0, disk: "none", limit: "none"},
		{name: "guest total waits on nothing once guest use gives none", guest: 0, empty: true, total: true, used: []string{"0"}, took: 0, disk: "none", limit: 100.0},
		{name: "guest total heeds its bound beside guest use", guest: time.Second, total: true, used: []string{"0"}, took: bound, disk: 30.0, limit: 100.0},
		{name: "the bound counts from the read's start", slowClock: 5 * time.Second, guest: stall, used: []string{"0"}, took: bound, disk: "none", limit: 100.0},
		{name: "caller gives up", guest: stall, used: []string{"0"}, giveUp: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			for range max(c.runs, 1) {
				synctest.Test(t, func(t *testing.T) {
					var asked sync.Once
					guestAsked, guestDone := make(chan struct{}), make(chan struct{})
					answer := func(request *http.Request, after time.Duration, result []map[string]any) (*http.Response, error) {
						time.Sleep(after)
						return vectorAnswer(request, result)
					}
					claims := func(total bool) []map[string]any {
						var samples []map[string]any
						for index, used := range c.used {
							labels := claim(podA, fmt.Sprintf("work-%d", index))
							switch {
							case total:
								samples = append(samples, sample(labels, "100"))
							case used != "":
								samples = append(samples, sample(labels, used))
							}
						}
						return samples
					}
					client := &http.Client{Transport: roundtrip.Func(func(request *http.Request) (*http.Response, error) {
						form, err := askedForm(request)
						if err != nil {
							return nil, err
						}
						query := form.Get("query")
						switch {
						case strings.Contains(query, "example_guest_"):
							asked.Do(func() { close(guestAsked) })
							if c.guest == stall || strings.Contains(query, "example_guest_total") {
								<-request.Context().Done()
								return nil, request.Context().Err()
							}
							defer close(guestDone)
							if c.empty {
								return answer(request, c.guest, nil)
							}
							return answer(request, c.guest, []map[string]any{sample(guestOf(podA, "uid-a"), "30")})
						case strings.Contains(query, "kube_pod_status_phase"):
							if c.noUID {
								return answer(request, c.required, []map[string]any{sample(stated(podA, map[string]string{"phase": "Running"}), "1")})
							}
							return answer(request, c.required, running(podA, "uid-a"))
						case strings.Contains(query, "pod_volume_used_bytes"):
							return answer(request, c.required, claims(false))
						case strings.Contains(query, "pod_volume_total_bytes"):
							return answer(request, c.required, claims(true))
						}
						return answer(request, c.required, nil)
					})}
					config := Config{Project: "example-project", Locations: exampleLocations, DiskVolume: "work", GuestDiskUsed: "example_guest_used"}
					if c.total {
						config.GuestDiskTotal = "example_guest_total"
					}
					clock := time.Now
					if c.slowClock > 0 {
						var slow sync.Once
						clock = func() time.Time {
							slow.Do(func() { time.Sleep(c.slowClock) })
							return time.Now()
						}
					}
					reader := New(t.Context(), config, client, clock, nil)
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					if c.giveUp {
						go func() {
							<-guestAsked
							synctest.Wait()
							cancel()
						}()
					}
					start := time.Now()
					readings, err := reader.Read(ctx, []Session{boundSession("session-a", podA)})
					if c.giveUp {
						if !errors.Is(err, context.Canceled) {
							t.Fatalf("the read the caller gave up on returned %v, want context.Canceled", err)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if took := time.Since(start); took != c.took {
						t.Errorf("the read took %s, want %s", took, c.took)
					}
					if a := readings[0]; a.State != StateRunning || figure(a.DiskBytes) != c.disk || figure(a.DiskLimit) != c.limit {
						t.Errorf("a's disk = %v of %v, want %v of %v, running", figure(a.DiskBytes), figure(a.DiskLimit), c.disk, c.limit)
					}
					if c.guest != stall {
						<-guestDone
					}
				})
			}
		})
	}
}

// A guest reading counts only where both kube-state-metrics and the reading name the same one uid.
func TestAGuestReadingNeedsTheSameUIDFromBothSources(t *testing.T) {
	t.Parallel()
	const unnamed, unlabelled, ended = "agent-session-unnamed", "agent-session-unlabelled", "agent-session-ended"
	answers := map[string][]map[string]any{
		"kube_pod_status_phase": slices.Concat([]map[string]any{sample(stated(unnamed, map[string]string{"phase": "Running"}), "1")},
			running(unlabelled, "uid-new"), running(ended, "uid-new"), []map[string]any{sample(stated(ended, map[string]string{"phase": "Succeeded"}), "1")}),
		"example_guest_used":    {sample(located(unnamed), "1"), sample(located(unlabelled), "2"), sample(guestOf(ended, "uid-new"), "3")},
		"pod_volume_used_bytes": {sample(claimOf(unnamed), "0"), sample(claimOf(unlabelled), "0"), sample(claimOf(ended), "0")},
	}
	for _, reading := range readGuestDisks(t, answers, http.DefaultClient, time.Now(), unnamed, unlabelled, ended) {
		if reading.DiskBytes != nil {
			t.Errorf("%s's disk use = %v, want none without one uid both sources name", reading.Pod, figure(reading.DiskBytes))
		}
	}
}

// A named volume is one claim, and the kubelet must give both readings of every claim a disk sums:
// otherwise that figure is not known.
func TestADiskFigureNeedsEveryClaimsReading(t *testing.T) {
	t.Parallel()
	const unread = "agent-session-unread"
	answers := map[string][]map[string]any{
		"kube_pod_status_phase": append(running(podA, "uid-a"), running(unread, "uid-unread")...),
		"example_guest_used":    {sample(guestOf(podA, "uid-a"), "30")},
		"pod_volume_used_bytes": {sample(claim(podA, "previous-work"), "10"), sample(claimOf(podA), "0"),
			sample(claimOf(unread), "30"), sample(claim(unread, "previous-work"), "NaN")},
		"pod_volume_total_bytes": {sample(claim(podA, "previous-work"), "100"), sample(claimOf(podA), "200"), sample(claimOf(unread), "100")},
	}
	for _, a := range readGuestDisks(t, answers, http.DefaultClient, time.Now(), podA, unread) {
		if a.DiskBytes != nil || a.DiskLimit != nil {
			t.Errorf("%s's named volume's two claims read %v of %v, want no figures", a.Pod, figure(a.DiskBytes), figure(a.DiskLimit))
		}
	}

	var calls atomic.Int32
	prometheus := fakePrometheus(t, map[string][]map[string]any{
		"pod_volume_used_bytes": {sample(claim(podA, "data"), "1"), sample(claim(podA, "work"), "2"), sample(claim(podB, "data"), "1"),
			sample(claim(unread, "data"), "30"), sample(claim(unread, "work"), "NaN")},
		"pod_volume_total_bytes": {sample(claim(podA, "data"), "10"), sample(claim(podB, "data"), "10"), sample(claim(podB, "work"), "20"),
			sample(claim(unread, "data"), "100")},
	}, &calls)
	defer prometheus.Close()
	reader := New(context.Background(), Config{Project: "example-project", Locations: exampleLocations, MonitoringAPI: prometheus.URL}, http.DefaultClient, time.Now, nil)
	readings, err := reader.Read(context.Background(), []Session{boundSession("session-a", podA), boundSession("session-b", podB),
		boundSession("session-unread", unread)})
	if err != nil {
		t.Fatal(err)
	}
	if a, b := readings[0], readings[1]; figure(a.DiskBytes) != 3.0 || a.DiskLimit != nil || b.DiskBytes != nil || figure(b.DiskLimit) != 30.0 {
		t.Errorf("disks = %v of %v and %v of %v, want 3 of no limit, and no use of 30: a sum needs every claim's reading",
			figure(a.DiskBytes), figure(a.DiskLimit), figure(b.DiskBytes), figure(b.DiskLimit))
	}
	if c := readings[2]; c.DiskBytes != nil || c.DiskLimit != nil {
		t.Errorf("%s's disk = %v of %v, want no figures: its second claim's use is not a number", c.Pod, figure(c.DiskBytes), figure(c.DiskLimit))
	}
}

// The guest reads the named disk volume's filesystem, so without a named volume its reading is no
// claim's use, even where the pod has one claim alone.
func TestAGuestReadingNeedsTheNamedDiskVolume(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	prometheus := fakePrometheus(t, map[string][]map[string]any{
		"kube_pod_status_phase":  running(podA, "uid-a"),
		"example_guest_used":     {sample(guestOf(podA, "uid-a"), "30")},
		"pod_volume_used_bytes":  {sample(claimOf(podA), "0")},
		"pod_volume_total_bytes": {sample(claimOf(podA), "100")},
	}, &calls)
	defer prometheus.Close()
	reader := New(context.Background(), Config{Project: "example-project", Locations: exampleLocations,
		GuestDiskUsed: "example_guest_used", MonitoringAPI: prometheus.URL}, http.DefaultClient, time.Now, nil)
	readings, err := reader.Read(context.Background(), []Session{boundSession("session-a", podA)})
	if err != nil {
		t.Fatal(err)
	}
	if a := readings[0]; a.DiskBytes != nil || figure(a.DiskLimit) != 100.0 {
		t.Errorf("a's disk without a named volume = %v of %v, want no use of 100: the guest reads the named volume", figure(a.DiskBytes), figure(a.DiskLimit))
	}
}

// Without a disk volume named, a pod's disk is the sum over its claims, each once, and not
// measured where the kubelet reads any of them as 0.
func TestASumOfClaimsIsNotMeasuredWhereTheKubeletReadsOneAsZero(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	prometheus := fakePrometheus(t, map[string][]map[string]any{
		"pod_volume_used_bytes":  {sample(claim(podA, "data"), "26402816"), sample(claim(podA, "work"), "0"), sample(claim(podB, "data"), "1"), sample(claim(podB, "work"), "2")},
		"pod_volume_total_bytes": {sample(claim(podA, "data"), "100"), sample(claim(podA, "work"), "200"), sample(claim(podB, "data"), "10"), sample(claim(podB, "work"), "20")},
	}, &calls)
	defer prometheus.Close()
	client, asked := askingClient(nil)
	reader := New(context.Background(), Config{Project: "example-project", Locations: exampleLocations, MonitoringAPI: prometheus.URL}, client, time.Now, nil)
	readings, err := reader.Read(context.Background(), []Session{boundSession("session-a", podA), boundSession("session-b", podB)})
	if err != nil {
		t.Fatal(err)
	}
	if a, b := readings[0], readings[1]; a.DiskBytes != nil || figure(a.DiskLimit) != 300.0 || figure(b.DiskBytes) != 3.0 || figure(b.DiskLimit) != 30.0 {
		t.Errorf("disks = %v of %v and %v of %v, want no use of 300, and 3 of 30", figure(a.DiskBytes), figure(a.DiskLimit), figure(b.DiskBytes), figure(b.DiskLimit))
	}
	const want = `max by (project_id, cluster_name, namespace_name, pod_name, persistentvolumeclaim_name) (kubernetes_io:pod_volume_used_bytes{pod_name=~"agent-session-a|agent-session-b",project_id="example-project",cluster_name="example-cluster",namespace_name="example-sessions",persistentvolumeclaim_name!=""})`
	found := false
	for _, query := range asked() {
		found = found || query.query == want
	}
	if !found {
		t.Errorf("the reads asked %v, want among them each claim's use once, %s", asked(), want)
	}
}

// Production answers the guest's queries by uid: the raw block claim's use is its guest's latest
// reading, against the size of the guest's filesystem, and a filesystem claim keeps the kubelet's
// figures.
func TestProductionAnswersTheGuestsQueries(t *testing.T) {
	t.Parallel()
	prometheus := recordedPrometheus(t, productionDisks)
	reader := New(context.Background(), Config{
		Project: "example-project", Locations: []Location{recordedMicroVMs, recordedSessions, recordedControl}, DiskVolume: "work",
		GuestDiskUsed:  "logging_googleapis_com:user_example_guest_used_bytes",
		GuestDiskTotal: "logging_googleapis_com:user_example_guest_total_bytes", MonitoringAPI: prometheus.URL,
	}, prometheus.Client(), time.Now, nil)
	readings, err := reader.Read(context.Background(), recordedPods)
	if err != nil {
		t.Fatal(err)
	}
	if block := readings[0]; figure(block.DiskBytes) != 4301578240.0 || figure(block.DiskLimit) != 52521566208.0 {
		t.Errorf("the raw block claim's disk = %v of %v, want its guest's 4301578240 of 52521566208", figure(block.DiskBytes), figure(block.DiskLimit))
	}
	if filesystem := readings[1]; figure(filesystem.DiskBytes) != 254239358976.0 || figure(filesystem.DiskLimit) != 316733652992.0 {
		t.Errorf("the filesystem claim's disk = %v of %v, want the kubelet's 254239358976 of 316733652992", figure(filesystem.DiskBytes), figure(filesystem.DiskLimit))
	}
}

// Production writes a minute in which the guest logged no line as a reading that counts no line,
// and it can be the latest of the five: the pod's disk use is then the latest minute that counts
// one, not "not measured".
func TestProductionAnswersAGuestWhoseLatestMinuteIsEmpty(t *testing.T) {
	t.Parallel()
	prometheus := recordedPrometheus(t, "testdata/production-empty-minute.json")
	reader := New(context.Background(), Config{
		Project: "example-project", Locations: []Location{recordedMicroVMs}, DiskVolume: "work",
		GuestDiskUsed:  "logging_googleapis_com:user_example_guest_used_bytes",
		GuestDiskTotal: "logging_googleapis_com:user_example_guest_total_bytes", MonitoringAPI: prometheus.URL,
	}, prometheus.Client(), time.Now, nil)
	readings, err := reader.Read(context.Background(), []Session{
		{ID: "session-quiet", Binding: Binding{Pod: "agent-session-quiet", Location: recordedMicroVMs}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if quiet := readings[0]; figure(quiet.DiskBytes) != 168551170048.0 || figure(quiet.DiskLimit) != 210241560576.0 {
		t.Errorf("the pod's disk = %v of %v, want its guest's latest minute with a line, 168551170048 of 210241560576", figure(quiet.DiskBytes), figure(quiet.DiskLimit))
	}
}
