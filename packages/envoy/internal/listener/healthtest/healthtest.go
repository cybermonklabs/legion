// Package healthtest opens the CI store for tests of the probes, and reads the answers of /readyz.
package healthtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Readyz is an answer of /readyz.
type Readyz struct {
	Code   int
	Status string
	Err    string
}

// ReadReadyz reads and closes response. A body that is no JSON shows in Status.
func ReadReadyz(t *testing.T, response *http.Response) Readyz {
	t.Helper()
	defer response.Body.Close()
	var body struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		return Readyz{Code: response.StatusCode, Status: fmt.Sprintf("no JSON body: %v", err)}
	}
	if got := response.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("/readyz Content-Type = %q, want application/json", got)
	}
	return Readyz{Code: response.StatusCode, Status: body.Status, Err: body.Error}
}

// OpenReadyCIStore opens the store on the connection of client, and waits for its cache.
func OpenReadyCIStore(t *testing.T, client *bus.Client) *cistore.Store {
	t.Helper()
	ci := listenertest.OpenCIStore(t, client.Conn, cistore.WithReplicas(1))
	if err := ci.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the CI store's cache: %v", err)
	}
	return ci
}

// OpenCIStoreOnItsOwnConnection opens the store on a connection that a test can close alone, and waits
// for its cache.
func OpenCIStoreOnItsOwnConnection(t *testing.T, uri string) (*cistore.Store, *natsgo.Conn) {
	t.Helper()
	conn, err := natsgo.Connect(uri)
	if err != nil {
		t.Fatalf("connect the CI store: %v", err)
	}
	t.Cleanup(conn.Close)
	ci := listenertest.OpenCIStore(t, bustest.Fixture(conn), cistore.WithReplicas(1))
	if err := ci.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the CI store's cache: %v", err)
	}
	return ci, conn
}

// RequireBucketMissing fails the test where bucket exists, which no listener may make.
func RequireBucketMissing(t *testing.T, js natsgo.JetStreamContext, bucket, when string) {
	t.Helper()
	if _, err := js.KeyValue(bucket); !errors.Is(err, natsgo.ErrBucketNotFound) {
		t.Fatalf("%s: the %s bucket is there (%v), want it missing: a listener created it", when, bucket, err)
	}
}
