//go:build natslive

// The helpers the service's tests share: a rig whose stores fanouttest.Stores made and whose
// durables the operator made as provisioning does, with envoy_context_records and its source into
// ENVOY_NOTIFICATIONS, a stand-in of Cipher that Dispatch's reads reach too, a replica of the
// service on a storage connection dialled as a deployment dials it, and the reads of its health.

package service_test

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// project is the project partition 0's authority writer reads.
const project = "INFRA"

// world is a rig with fan-out's stores and the durables of partitions partitions, as its operator
// reaches it, with a stand-in of Cipher.
type world struct {
	rig        *fanouttest.Rig
	partitions uint32
	ops        fanouttest.Operators
	heads      *fanouttest.Heads
	// cipherURL is the stand-in's base URL, which answers each project of Cipher's
	// GET /v1/project-repositories with no repository and every other path 404, Dispatch's
	// membership answer among them, so a pass names no project's visibility.
	cipherURL   string
	dispatchURL string
	// tokenFile is a file holding a projected token, which the stand-in takes for Cipher and
	// Dispatch alike.
	tokenFile string
}

// startWorld starts a rig of options whose fan-out user reads through the durables of partitions
// partitions, on ENVOY_NOTIFICATIONS and on both reader buckets, each member keeping its store in
// memory under /dev/shm (fanouttest.RequireStoresInMemory), since no test of the package rests on a
// store that outlives its server; makes fan-out's stores, envoy_context_records and its source, and
// each durable as provisioning does (scan.ConsumerConfig, scan.ReaderConsumerConfig), and starts the
// stand-in of Cipher.
func startWorld(t *testing.T, partitions uint32, options fanouttest.Options) *world {
	t.Helper()
	return startWorldOf(t, fanouttest.RigConfig{}, partitions, options)
}

const storeRoom = 16 << 20

func startWorldOf(t *testing.T, config fanouttest.RigConfig, partitions uint32, options fanouttest.Options) *world {
	t.Helper()
	for p := range partitions {
		config.Durables = append(config.Durables, scan.Durable(p))
	}
	config.Partitions, config.StoreRoom = partitions, cmp.Or(options.StoreRoom, storeRoom)
	rig := fanouttest.StartRig(t, config)
	fanouttest.RequireStoresInMemory(t, rig)
	ops := rig.ConnectOperators(t, 0)
	options.Partitions = partitions
	fanouttest.Stores(t, ops, options)
	w := &world{rig: rig, partitions: partitions, ops: ops, heads: fanouttest.ContextHeads(t, ops), cipherURL: startCipher(t)}
	w.tokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(w.tokenFile, []byte("a.projected.token"), 0o600); err != nil {
		t.Fatalf("write the projected token's file: %v", err)
	}
	for p := range partitions {
		if _, err := ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, scan.ConsumerConfig(p)); err != nil {
			t.Fatalf("create partition %d's durable: %v", p, err)
		}
	}
	return w
}

// startCipher starts the stand-in of Cipher and answers its base URL.
func startCipher(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/project-repositories" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(wire.ProjectRepositoriesResponse{Project: r.URL.Query().Get("project"), Repositories: []string{}})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// options are holder's service options on the world: the world's partition count, a Batch of 16
// and a context cap of 8, partition 0's authority writer reading project from the stand-in each
// half second, a quarter-second contention, and each other time at the spec's constant.
func (w *world) options(holder string) service.Options {
	return service.Options{
		Settings: service.Values{
			Holder:            holder,
			Partitions:        w.partitions,
			Batch:             16,
			ContextCap:        8,
			Projects:          []string{project},
			CipherURL:         w.cipherURL,
			CipherTokenFile:   w.tokenFile,
			DispatchURL:       cmp.Or(w.dispatchURL, w.cipherURL),
			DispatchTokenFile: w.tokenFile,
			DrainLimit:        30 * time.Second,
		},
		CopyTTL:               store.CopyTTL,
		CheckpointEvery:       store.CheckpointEvery,
		LivenessEvery:         store.LivenessEvery,
		ContendEvery:          250 * time.Millisecond,
		FenceRefreshEvery:     store.FenceRefreshEvery,
		AuthorityPassEvery:    500 * time.Millisecond,
		AuthorityRewriteEvery: protocol.AuthorityRewriteInterval,
		ReadinessEvery:        service.ReadinessEvery,
		AbsenceLimit:          protocol.AbsenceLimit,
		RetirementResendEvery: store.RetirementResolveEvery,
		WakeAfter:             protocol.WakeAfter,
	}
}

// replica is a running service, on a storage connection and a pinned connection of its own, both
// through proxy, so a fault of the proxy reaches both.
type replica struct {
	*service.Service
	holder string
	conn   *natsgo.Conn
	proxy  *testnats.Proxy
	health *httptest.Server
}

// start runs the service of opts, on a storage connection to member dialled as a deployment dials
// it, through a proxy of its own, and a pinned connection through the same proxy, and serves its
// Handler, until the test ends: then it drains the service, if the test did not, and closes both
// connections.
func (w *world) start(t *testing.T, member int, opts service.Options) *replica {
	t.Helper()
	return w.startWith(t, member, opts, nil)
}

func (w *world) startWith(t *testing.T, member int, opts service.Options, before func(*testnats.Proxy)) *replica {
	t.Helper()
	conn, proxy := w.rig.DialStorage(t, member)
	if before != nil {
		before(proxy)
	}
	opts.Pinned = w.rig.KeepPinned(t, proxy.URL())
	s, err := service.Run(conn, opts)
	if err != nil {
		t.Fatalf("run the service of %s: %v", opts.Settings.Holder, err)
	}
	r := &replica{Service: s, holder: opts.Settings.Holder, conn: conn, proxy: proxy, health: httptest.NewServer(s.Handler())}
	t.Cleanup(func() {
		r.health.Close()
		proxy.Restore()
		if err := s.Drain(testnats.Context(t)); err != nil {
			t.Errorf("drain the service of %s: %v", r.holder, err)
		}
		conn.Close()
	})
	return r
}

// read is the replica's answer on path, /healthz or /readyz: its status code and its body, which
// must decode as listenerwire.Health.
func (r *replica) read(t *testing.T, path string) (int, listenerwire.Health) {
	t.Helper()
	resp, err := http.Get(r.health.URL + path)
	if err != nil {
		t.Fatalf("GET %s of %s: %v", path, r.holder, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s of %s: %v", path, r.holder, err)
	}
	var health listenerwire.Health
	if err := json.Unmarshal(body, &health); err != nil {
		t.Fatalf("%s of %s answered %d with %q, which does not decode as listenerwire.Health: %v", path, r.holder, resp.StatusCode, body, err)
	}
	return resp.StatusCode, health
}

// answer is one read of both health paths.
type answer struct {
	Healthz, Readyz int
	Health          listenerwire.Health
}

func (r *replica) metrics(t *testing.T) string {
	t.Helper()
	resp, err := http.Get(r.health.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics of %s: %v", r.holder, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/metrics of %s answered %d: %v", r.holder, resp.StatusCode, err)
	}
	return string(body)
}

// both reads /healthz, then /readyz, and answers both codes with /readyz's body.
func (r *replica) both(t *testing.T) answer {
	t.Helper()
	healthz, _ := r.read(t, "/healthz")
	readyz, health := r.read(t, "/readyz")
	return answer{Healthz: healthz, Readyz: readyz, Health: health}
}

// awaitHealth waits until both paths answer status with healthz and readyz, and answers the read.
func (r *replica) awaitHealth(t *testing.T, what, status string, healthz, readyz int) answer {
	t.Helper()
	return testwait.Until(t, what, func() (answer, bool) {
		a := r.both(t)
		return a, a.Health.Status == status && a.Healthz == healthz && a.Readyz == readyz
	})
}

// awaitOwned waits until the replica runs every partition of the world.
func (w *world) awaitOwned(t *testing.T, r *replica, what string) {
	t.Helper()
	want := make([]uint32, w.partitions)
	for p := range want {
		want[p] = uint32(p)
	}
	testwait.Until(t, what, func() ([]uint32, bool) {
		owned := r.Owned()
		return owned, slices.Equal(owned, want)
	})
}
