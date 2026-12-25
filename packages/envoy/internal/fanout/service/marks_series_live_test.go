//go:build natslive

package service_test

import (
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

var update = flag.Bool("update", false, "write testdata/served-series.txt from what the service serves now")

var servedSeriesFile = filepath.Join("testdata", "served-series.txt")

// metricsOf is s's /metrics: its body, and each sample by its name and labels as the body writes
// them, with its value.
func metricsOf(t *testing.T, s *service.Service) (string, map[string]string) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics answered %d: %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	samples := map[string]string{}
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		at := strings.LastIndexByte(line, ' ')
		samples[line[:at]] = line[at+1:]
	}
	return body, samples
}

// markSeriesOptions are holder's options on w with the mark rows wired and ENVOY_MARKS_ON_OBJECT
// object.
func markSeriesOptions(w *holdWorld, holder, object string) service.Options {
	opts := w.options(holder)
	opts.Settings.Marks, opts.Settings.MarksOnObject = true, object
	opts.Settings.OwnerLanes = []string{nativeaccounts.RigOwner}
	opts.Marks = &service.MarksOptions{}
	return opts
}

// The service serves every mark series from its start at its true value: the replica-wide series
// at 0, envoy_marks_partitions_configured at the configuration's partition count, the marks-on
// object's series at 0 under none, and no ends lag before a partition's activation has read its
// checkpoint; once the replica runs its partitions, each partition's held sessions and reconcile
// holds at 0 and its ends lag, its partition label in base 10 as listenerwire.PartitionToken writes
// partition keys, for partitions 0, 7 and 10 among them. A named object reads 0 while the stand-in
// answers it absent, and 1 once it answers it present and the reader reads it again.
func TestTheServiceServesEveryMarkSeries(t *testing.T) {
	t.Parallel()
	t.Run("under none, from the start", func(t *testing.T) {
		w := startHoldWorld(t, 11, fanouttest.Options{Marks: true})
		r := w.run(t, 0, markSeriesOptions(w, "replica-a", marksobject.SettingNone), nil)
		_, first := metricsOf(t, r.Service)
		for name, want := range map[string]string{
			service.CopyUnhandledAgeSeries:                           "0",
			service.CopyAgeReadsPendingSeries:                        "0",
			service.RestoredUntouchedSeries:                          "0",
			service.StartGuardFailingSeries + `{last_answer="none"}`: "0",
			service.MarksOnObjectSeries:                              "0",
			service.PartitionsConfiguredSeries:                       "11",
		} {
			if got, ok := first[name]; !ok || got != want {
				t.Errorf("from the start %s reads %q (served %t), want %s", name, got, ok, want)
			}
		}
		for sample := range first {
			if strings.HasPrefix(sample, service.EndsLagSeries) {
				t.Errorf("from the start, before any partition's activation, the service serves %s", sample)
			}
		}
		w.awaitOwned(t, r.Service, "the replica to run all 11 partitions")
		testwait.Until(t, "each partition's series at 0 and its ends lag served", func() ([]string, bool) {
			_, samples := metricsOf(t, r.Service)
			var wrong []string
			for p := range uint32(11) {
				token := listenerwire.PartitionToken(p)
				want := []string{fmt.Sprintf(`%s{partition=%q}`, service.HeldSessionsSeries, token)}
				for _, step := range []string{"fence", "planted_key", "reconcile_put"} {
					want = append(want, fmt.Sprintf(`%s{partition=%q,step=%q,key=""}`, service.ReconcileHeldSeries, token, step))
				}
				for _, sample := range want {
					if samples[sample] != "0" {
						wrong = append(wrong, sample+"="+samples[sample])
					}
				}
				if _, ok := samples[fmt.Sprintf(`%s{partition=%q}`, service.EndsLagSeries, token)]; !ok {
					wrong = append(wrong, service.EndsLagSeries+" of partition "+token+" not served")
				}
			}
			return wrong, len(wrong) == 0
		})
		_, samples := metricsOf(t, r.Service)
		tokens := map[string]bool{}
		for p := range uint32(11) {
			tokens[fmt.Sprintf(`%s{partition=%q}`, service.EndsLagSeries, listenerwire.PartitionToken(p))] = true
		}
		for _, p := range []string{"0", "7", "10"} {
			if _, ok := samples[service.EndsLagSeries+`{partition="`+p+`"}`]; !ok {
				t.Errorf("%s carries no partition label %q", service.EndsLagSeries, p)
			}
		}
		for sample := range samples {
			if strings.HasPrefix(sample, service.EndsLagSeries+"{") && !tokens[sample] {
				t.Errorf("%s is served as %s, whose partition label is not the partition's token", service.EndsLagSeries, sample)
			}
		}
	})

	t.Run("a named object, absent then present", func(t *testing.T) {
		w := startHoldWorld(t, 1, fanouttest.Options{Marks: true})
		stand := fanouttest.NewMarksObject(t)
		stand.Set(fanouttest.MarksObjectAbsent)
		object, err := marksobject.New("gs://marks-on/stack", option.WithEndpoint(stand.URL()+"/storage/v1/"), option.WithoutAuthentication())
		if err != nil {
			t.Fatalf("the marks-on object reader: %v", err)
		}
		t.Cleanup(func() { _ = object.Close() })
		fake := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
		object.Pace(fake, time.Hour)
		opts := markSeriesOptions(w, "replica-a", "gs://marks-on/stack")
		opts.Marks.Object = object
		r := w.run(t, 0, opts, nil)
		read := func(want string) {
			t.Helper()
			testwait.Until(t, service.MarksOnObjectSeries+" to read "+want, func() (string, bool) {
				_, samples := metricsOf(t, r.Service)
				return samples[service.MarksOnObjectSeries], samples[service.MarksOnObjectSeries] == want
			})
		}
		read("0")
		stand.Set(fanouttest.MarksObjectFound)
		fake.Advance(marksobject.AbsentEvery)
		read("1")
	})
}

// A replica that wires the marks serves on /metrics exactly the series of its list, from its start:
// each # TYPE line of its /metrics is a line of testdata/served-series.txt, and each line of the
// file is one it serves. With -update the test writes the file from what it read.
func TestTheServiceServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	w := startHoldWorld(t, 1, fanouttest.Options{Marks: true})
	r := w.run(t, 0, markSeriesOptions(w, "replica-a", marksobject.SettingNone), nil)
	body, _ := metricsOf(t, r.Service)
	var served []string
	for line := range strings.Lines(body) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "# TYPE ") {
			served = append(served, line)
		}
	}
	slices.Sort(served)
	if *update {
		if err := os.WriteFile(servedSeriesFile, []byte(strings.Join(served, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", servedSeriesFile, err)
		}
		return
	}
	raw, err := os.ReadFile(servedSeriesFile)
	if err != nil {
		t.Fatalf("read %s (go test -tags natslive -run '^TestTheServiceServesEverySeriesOfItsList$' ./internal/fanout/service/ -update writes it): %v", servedSeriesFile, err)
	}
	var listed []string
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line != "" {
			listed = append(listed, line)
		}
	}
	var missing, unlisted []string
	for _, line := range listed {
		if !slices.Contains(served, line) {
			missing = append(missing, line)
		}
	}
	for _, line := range served {
		if !slices.Contains(listed, line) {
			unlisted = append(unlisted, line)
		}
	}
	if len(missing) > 0 || len(unlisted) > 0 {
		t.Fatalf("the service's /metrics differs from %s (-update writes it again):\nlisted and not served:\n%s\nserved and not listed:\n%s",
			servedSeriesFile, strings.Join(missing, "\n"), strings.Join(unlisted, "\n"))
	}
}
