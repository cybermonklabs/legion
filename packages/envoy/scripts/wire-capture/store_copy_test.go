//go:build wirecapture

package wirecapture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/listenerwire"
)

func (s *store) copy(t *testing.T, name string, fixture inputs) *store {
	t.Helper()
	s.conn.Close()
	s.server.Stop(t)
	if s.catchup != nil {
		for _, member := range s.catchup.Servers {
			member.Stop(t)
		}
	}
	database, err := url.Parse(s.databaseURL)
	if err != nil {
		t.Fatalf("parse the database to copy: %v", err)
	}
	server, address := testnats.StartConfig(t, s.config, []string{"-js"}, true)
	server.Stop(t)
	copyDirectory(t, s.server.StoreDir(), server.StoreDir())
	copied := &store{name: name, url: address, server: server, config: s.config, listenerSeed: s.listenerSeed, redeliveryLease: s.redeliveryLease,
		databaseURL: testdb.DatabaseOn(t, os.Getenv(postgresVariable), strings.TrimPrefix(database.Path, "/"), "wire_capture_copy")}
	if s.catchup != nil {
		copied.catchup = testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
			ResponseThreshold: time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond,
			SessionIDs:        []string{fixture.Catchup.Session}, DaemonTokens: []string{fixture.Catchup.DaemonToken},
		})
		for _, member := range copied.catchup.Servers {
			member.Stop(t)
		}
		for i, member := range copied.catchup.Servers {
			copyDirectory(t, s.catchup.Servers[i].StoreDir(), member.StoreDir())
		}
		for _, member := range copied.catchup.Servers {
			member.Start(t)
		}
		copied.catchup.AwaitReady(t)
		for _, member := range s.catchup.Servers {
			member.Start(t)
		}
		s.catchup.AwaitReady(t)
	}
	server.Start(t)
	copied.conn = testnats.Connect(t, address)
	copied.standIn(t)
	s.server.Start(t)
	s.conn = testnats.Connect(t, s.url)
	s.standIn(t)
	return copied
}

func copyDirectory(t *testing.T, source, target string) {
	t.Helper()
	if err := os.RemoveAll(target); err != nil {
		t.Fatalf("clear the test-owned store %s: %v", target, err)
	}
	if err := os.CopyFS(target, os.DirFS(source)); err != nil {
		t.Fatalf("copy the stopped store %s to %s: %v", source, target, err)
	}
}

// Each restart is read after the same startup events and one second with no new causal traffic.
// The process clocks are real: no program has a process-level clock setting, and none is added.
func (st *stack) startPoint(t *testing.T) {
	t.Helper()
	for _, name := range []string{"delivery-events", "delivery-jobs", "legion-state-events"} {
		st.awaitCount(t, dispatchProgram, "the intake bind for "+name, func(o wirerecord.Operation) bool {
			return o.Direction == "client" && o.Verb == "PUB" && strings.HasPrefix(o.Subject, "$JS.API.CONSUMER.CREATE.") && strings.Contains(o.Subject, "."+name)
		}, 1)
	}
	st.settle(t)
}

func (st *stack) restartSnapshot(t *testing.T) storeRead {
	t.Helper()
	st.checkSweep(t, "snapshot_before", 0)
	read := st.store.snapshot(t)
	st.checkSweep(t, "snapshot_after", 0)
	return read
}

func (st *stack) settle(t *testing.T) {
	t.Helper()
	last, quietSince := -1, time.Now()
	await(t, stepBound, st.label+": one second without a new causal operation", func() (string, bool) {
		capture := st.recorder.Capture()
		timers := wirerecord.TimerTraffic(capture)
		count := 0
		for name, operations := range capture.Programs {
			count += len(operations) - len(timers.Programs[name])
		}
		if count != last {
			last, quietSince = count, time.Now()
		}
		return fmt.Sprintf("%d causal operations, quiet for %s", count, time.Since(quietSince)), time.Since(quietSince) >= time.Second
	})
}

func (st *stack) capture(t *testing.T) wirerecord.Capture {
	t.Helper()
	capture := st.recorder.Capture()
	capture.FixedValues = fixtureValues(t, st.fixture)
	return capture
}

var fixtureWords = regexp.MustCompile(`[A-Za-z0-9]+`)

func fixtureValues(t *testing.T, fixture inputs) []string {
	t.Helper()
	fixed := map[string]bool{}
	var read func(any)
	read = func(value any) {
		switch value := value.(type) {
		case string:
			fixed[value] = true
			for _, token := range fixtureWords.FindAllString(value, -1) {
				fixed[token] = true
			}
			if json.Valid([]byte(value)) {
				var nested any
				decoder := json.NewDecoder(strings.NewReader(value))
				decoder.UseNumber()
				if decoder.Decode(&nested) == nil {
					read(nested)
				}
			}
		case json.Number:
			fixed[string(value)] = true
		case []any:
			for _, each := range value {
				read(each)
			}
		case map[string]any:
			for _, each := range value {
				read(each)
			}
		}
	}
	files := [][]byte{inputsJSON}
	seen := map[string]bool{}
	for _, step := range fixture.Steps {
		if step.Fixture == "" || seen[step.Fixture] {
			continue
		}
		seen[step.Fixture] = true
		raw, err := os.ReadFile(filepath.Join("..", "fixtures", "github", step.Fixture))
		if err != nil {
			t.Fatalf("read fixed values from %s: %v", step.Fixture, err)
		}
		files = append(files, raw)
	}
	for _, raw := range files {
		var value any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("decode fixed fixture values: %v", err)
		}
		read(value)
	}
	for i := range catchuptest.EndpointSubjects() {
		fixed[fmt.Sprintf("%032x", i+1)] = true
	}
	delete(fixed, "")
	return slices.Sorted(maps.Keys(fixed))
}
