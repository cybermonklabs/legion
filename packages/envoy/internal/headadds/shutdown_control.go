package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

const shutdownScenarioEnv = "HEADADDS_SHUTDOWN_SCENARIO"
const shutdownWriterCommand = "shutdown-census-writer"
const shutdownWriterReady = "shutdown census writer ready"
const shutdownOnlyKey = "census.shutdown-only"

func TestShutdownCensusStateIsRejected(t *testing.T) {
	if scenario := os.Getenv(shutdownScenarioEnv); scenario != "" {
		checkShutdownCensusScenario(t, scenario)
		return
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct {
		name, rejection string
	}{
		{name: "none"},
		{name: "key", rejection: "listener: after exit, the head, with "},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			cmd := exec.CommandContext(testwait.Context(t), binary, "-test.v", "-test.run=^TestShutdownCensusStateIsRejected$", "-test.timeout=1m")
			cmd.Env = append(os.Environ(), shutdownScenarioEnv+"="+scenario.name, "DISPATCH_TEST_DATABASE_URL=", "DISPATCH_TEST_DATABASE_URL_FROM=")
			output, err := cmd.CombinedOutput()
			text := string(output)
			t.Logf("%s", text)
			if !strings.Contains(text, "pre-stop census state is clean") || !strings.Contains(text, "post-stop census state matches "+scenario.name) {
				t.Fatalf("the %s control did not establish its pre-stop and post-stop state: %v", scenario.name, err)
			}
			if scenario.rejection == "" {
				if err != nil {
					t.Fatalf("the comparison rejected a stop with no census addition: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("the comparison accepted a shutdown-only census %s", scenario.name)
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(text, scenario.rejection) {
				t.Fatalf("the %s control failed without its post-exit census rejection: %v", scenario.name, err)
			}
		})
	}
}

func checkShutdownCensusScenario(t *testing.T, scenario string) {
	t.Helper()
	if scenario != "none" && scenario != "key" {
		t.Fatalf("unknown shutdown census scenario %q", scenario)
	}
	first := shutdownCensusObservation(t, "none")
	head := shutdownCensusObservation(t, scenario)
	compare(t, "listener", first, first, head)
	checkListenerCensusKeys(t, head)
}

func shutdownCensusObservation(t *testing.T, scenario string) observation {
	t.Helper()
	r := newRun(t, headRun)
	if _, err := r.js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.KnownSessionBucket}); err != nil {
		t.Fatal(err)
	}
	r.before = r.state(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := startProcess(t, "shutdown census writer", exec.Command(binary, shutdownWriterCommand, r.proxy.URL(), scenario))
	testwait.Until(t, "the shutdown writer to be ready", func() (string, bool) {
		p.running(t)
		output := p.stderr.String()
		return output, logged(output, shutdownWriterReady, nil)
	})
	o := r.observe(t, program{name: "listener"}, p, "", time.Now())
	if !slices.Equal(o.held, r.before) || len(o.censusKeys) != 0 {
		t.Fatalf("the %s control had census state before stop: resources %q, census keys %q", scenario, o.held, o.censusKeys)
	}
	t.Logf("%s: pre-stop census state is clean", scenario)
	held, keys := r.state(t), r.censusKeys(t)
	var wantKeys []string
	if scenario == "key" {
		wantKeys = []string{shutdownOnlyKey}
	}
	if !slices.Equal(held, r.before) || !slices.Equal(keys, wantKeys) {
		t.Fatalf("the %s control left resources %q and census keys %q after exit, want %q and %q", scenario, held, keys, r.before, wantKeys)
	}
	t.Logf("post-stop census state matches %s: resources %q, census keys %q", scenario, held, keys)
	return o
}

func runShutdownCensusWriter(args []string) int {
	if len(args) != 2 || args[1] != "none" && args[1] != "key" {
		fmt.Fprintln(os.Stderr, "shutdown-census-writer requires a NATS URL and none or key")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	eventline.Start(eventline.Listener, "shutdown-census-control")
	defer eventline.Stop()
	conn, err := natsgo.Connect(args[0], natsgo.NoReconnect())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer conn.Close()
	js, err := conn.JetStream(natsgo.MaxWait(stopBound))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	kv, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Fprintf(os.Stderr, "{\"msg\":%q}\n", shutdownWriterReady)
	<-ctx.Done()
	if args[1] == "key" {
		if _, err := kv.Put(shutdownOnlyKey, []byte("shutdown")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	return 0
}
