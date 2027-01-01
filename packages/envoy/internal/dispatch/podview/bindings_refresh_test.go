package podview

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/roundtrip"
)

const fixtureHealthyExporter = `[{"metric":{"project_id":"example-project","cluster":"example-cluster","namespace":"pod-owner-metrics","job":"pod-owner-metrics","podview_exporter_health":"1"},"value":[1797959700,"1"]}]`

func TestConcurrentBindingsShareOneRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{}, 2)
		finish := make(chan struct{})
		client := &http.Client{Transport: roundtrip.Func(func(req *http.Request) (*http.Response, error) {
			started <- struct{}{}
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-finish:
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"success","data":{"resultType":"vector","result":` + fixtureHealthyExporter + `}}`))}, nil
			}
		})}
		reader := New(t.Context(), Config{Project: "example-project", Locations: exampleLocations}, client, time.Now, nil)
		firstCtx, cancelFirst := context.WithCancel(t.Context())
		defer cancelFirst()
		first, second := make(chan error, 1), make(chan error, 1)
		go func() { _, err := reader.Bindings(firstCtx); first <- err }()
		<-started
		go func() { _, err := reader.Bindings(t.Context()); second <- err }()
		synctest.Wait()
		if got := len(started); got != 0 {
			t.Errorf("a second caller started %d duplicate Monitoring reads", got)
		}
		cancelFirst()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled caller got %v, want context.Canceled", err)
		}
		close(finish)
		if err := <-second; err != nil {
			t.Errorf("remaining caller lost the shared refresh: %v", err)
		}
	})
}

func TestStoredBindingsAreThoseOfAFinishedReadAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, finish := make(chan struct{}), make(chan string)
		client := &http.Client{Transport: roundtrip.Func(func(*http.Request) (*http.Response, error) {
			started <- struct{}{}
			body := `{"status":"success","data":{"resultType":"vector","result":` + <-finish + `}}`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		reader := New(t.Context(), Config{Project: "example-project", Locations: exampleLocations}, client, time.Now, nil)
		stored := func(when string, want bool) {
			t.Helper()
			if kept, got := reader.StoredBindings(); got != want || (kept != nil) != want {
				t.Errorf("%s the bindings are from memory: %t, and the answer holds some: %t, want %t for both", when, got, kept != nil, want)
			}
		}
		read := func(samples string) error {
			done := make(chan error, 1)
			go func() { _, err := reader.Bindings(t.Context()); done <- err }()
			<-started
			stored("while a read of them runs,", false)
			finish <- samples
			return <-done
		}
		stored("before the first read", false)
		if err := read(fixtureHealthyExporter); err != nil {
			t.Fatal(err)
		}
		stored("after a read", true)
		reader.seriesMu.Lock()
		stored("behind a lock", false)
		reader.seriesMu.Unlock()
		time.Sleep(SeriesTTL)
		stored("once they are too old,", false)
		if err := read(`[]`); err == nil {
			t.Fatal("a dark exporter gave bindings")
		}
		stored("after a read that failed", false)
	})
}

func TestBindingsDistinguishDarkExporterFromEmptyRoster(t *testing.T) {
	for _, tc := range []struct {
		name, samples string
		unavailable   bool
	}{
		{"dark", `[]`, true},
		{"healthy empty", fixtureHealthyExporter, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: roundtrip.Func(func(*http.Request) (*http.Response, error) {
				body := `{"status":"success","data":{"resultType":"vector","result":` + tc.samples + `}}`
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			reader := New(t.Context(), Config{Project: "example-project", Locations: exampleLocations}, client, time.Now, nil)
			bindings, err := reader.Bindings(t.Context())
			if len(bindings) != 0 || (err != nil) != tc.unavailable {
				t.Fatalf("bindings = %v, error = %v, want no binding and unavailable = %t", bindings, err, tc.unavailable)
			}
		})
	}
}
