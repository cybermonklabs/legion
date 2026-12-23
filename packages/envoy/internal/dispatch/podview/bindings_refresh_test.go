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
)

func TestConcurrentBindingsShareOneRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{}, 2)
		finish := make(chan struct{})
		client := &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
			started <- struct{}{}
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-finish:
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"success","data":{"resultType":"vector","result":[]}}`))}, nil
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
