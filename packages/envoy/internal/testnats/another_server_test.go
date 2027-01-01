//go:build unix

package testnats

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

func endOf(t *testing.T, start func(testing.TB)) string {
	t.Helper()
	test := &fatalRecorder{TB: t}
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		start(test)
	}()
	<-returned
	return test.message
}

func nameServer(t *testing.T, file string) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(cmdtest.AnotherServerEnv, fmt.Sprintf("%x:%s", sha256.Sum256(data), file))
}

func TestAServerFileWithAnotherSumEndsTheTest(t *testing.T) {
	// Not parallel: t.Setenv.
	file := filepath.Join(t.TempDir(), "another")
	if err := os.WriteFile(file, []byte("another build"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(cmdtest.AnotherServerEnv, strings.Repeat("0", 64)+":"+file)
	for name, start := range map[string]func(testing.TB){
		"one server": func(t testing.TB) { Start(t) },
		"a cluster":  func(t testing.TB) { StartCluster(t, 3) },
	} {
		if why := endOf(t, start); !strings.Contains(why, "has the SHA-256") {
			t.Errorf("%s from a file with another sum ended the test with %q, want its sum", name, why)
		}
	}
}

func TestARunOnAnotherServerRefusesGoModsBuild(t *testing.T) {
	// Not parallel: t.Setenv.
	nameServer(t, cmdtest.BuildCommand(t, cmdtest.Command{Name: "nats-server", Target: "github.com/nats-io/nats-server/v2"}))
	for _, c := range []struct {
		name  string
		start func(testing.TB)
		why   string
	}{
		{"the named file", func(t testing.TB) { Start(t) }, "which is go.mod's build"},
		{"a server of the test's own options", func(t testing.TB) {
			StartOptions(t, &natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true})
		}, "runs go.mod's build in the test's own process"},
		{"three servers of a split", func(t testing.TB) { StartSplit(t, natsgo.StreamConfig{Name: "SPLIT"}) }, "runs go.mod's build in the test's own process"},
		{"a hub process", func(t testing.TB) { StartCalloutHubProcess(t, "hubprocess", NewCalloutKeys(t)) }, "runs go.mod's build"},
	} {
		if why := endOf(t, c.start); !strings.Contains(why, c.why) {
			t.Errorf("%s ended the test with %q, want %q", c.name, why, c.why)
		}
	}
}
