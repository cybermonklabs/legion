package storeaudit_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

func (c *cluster) bucketsCreate(t testing.TB, replicas int) string {
	t.Helper()
	seed := filepath.Join(t.TempDir(), "admin.seed")
	if err := os.WriteFile(seed, []byte(c.admin.seed), 0o600); err != nil {
		t.Fatal(err)
	}
	program := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: filepath.Join(moduleRoot, "infra"), Target: "./cmd/envoy-infra"})
	cmd := exec.CommandContext(testwait.Context(t), program, "buckets", "create", "--nats", c.URLs[0], "--inbox-prefix", targetInbox, "--replicas", strconv.Itoa(replicas))
	cmd.Env = []string{"NATS_NKEY_SEED_FILE=" + seed, "HOME=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	t.Logf("$ %s\n%s", cmd, out)
	if err != nil {
		t.Fatalf("envoy-infra buckets create: %v", err)
	}
	return fmt.Sprintf("envoy-infra buckets create --replicas %d", replicas)
}

func (c *cluster) apply(t testing.TB) string {
	t.Helper()
	conn := c.connect(t, 0)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Minute)
	defer cancel()
	var changes []reconcile.Change
	testwait.UntilPolling(t, poll, "the table's Apply", func() (string, bool) {
		made, err := reconcile.Apply(ctx, conn, topology.Declared())
		changes = append(changes, made...)
		switch {
		case err == nil:
			return "", true
		case ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || reconcile.IsMomentary(err)):
			return err.Error(), false
		}
		t.Fatalf("the table's Apply refused: %v", err)
		return "", false
	})
	return fmt.Sprintf("the table's Apply: %v", changes)
}

func (c *cluster) runMakers(t testing.TB, makers ...process) []string {
	t.Helper()
	tokens := t.TempDir()
	var launches []*launch
	for _, p := range makers {
		launches = append(launches, c.launch(t, p, tokens, true))
	}
	c.startCallout(t, "", launches...)
	admin := c.connect(t, 0)
	starts := make([]*started, len(launches))
	served := func(i int) {
		l := launches[i]
		testwait.UntilPolling(t, poll, "the maker "+l.process.name+" to serve", func() (string, bool) {
			if starts[i].exited() {
				t.Fatalf("the maker %s ended before it served:\n%s", l.process.name, starts[i].Output.String())
			}
			return lastLines(starts[i].Output.String(), 20), l.serves(t, starts[i])
		})
	}
	var did []string
	for i, l := range launches {
		starts[i] = l.start(t, "the maker "+l.process.name)
		if i == 0 {
			served(0)
		}
		did = append(did, fmt.Sprintf("a start of %s with %v", l.process.name, l.settings))
	}
	for i := range launches[1:] {
		served(i + 1)
	}
	testwait.UntilPolling(t, poll, "the store that each maker makes", func() ([]string, bool) {
		held := c.stores(t, admin)
		return held, !slices.ContainsFunc(makers, func(p process) bool { return p.makes != "" && !slices.Contains(held, p.makes) })
	})
	for _, s := range starts {
		s.stop(t)
	}
	c.StopCallout(t)
	return did
}

func (c *cluster) markPrivateProjectsSynced(t testing.TB) string {
	t.Helper()
	bucket, err := c.jetStream(t).KeyValue(bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.PrivateProjectsBucket, err)
	}
	if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
		t.Fatalf("mark %s synced: %v", bus.PrivateProjectsBucket, err)
	}
	return fmt.Sprintf("the admin put %s in %s", bus.PrivateProjectsSyncedKey, bus.PrivateProjectsBucket)
}

func (c *cluster) fillApplied(t testing.TB) []string {
	t.Helper()
	did := []string{c.bucketsCreate(t, 3), c.apply(t)}
	did = append(did, c.runMakers(t, sessionListener())...)
	return append(did, c.markPrivateProjectsSynced(t))
}

func (c *cluster) fillFirst(t testing.TB) []string {
	t.Helper()
	makers := []process{sessionListener().with("ENVOY_NATS_REPLICAS", "1")}
	for _, p := range processes() {
		makers = append(makers, p.withoutSwitch().with("ENVOY_NATS_REPLICAS", "1"))
	}
	did := []string{c.bucketsCreate(t, 1)}
	did = append(did, c.runMakers(t, makers...)...)
	did = append(did, c.apply(t), c.markPrivateProjectsSynced(t))
	js := c.jetStream(t)
	for _, store := range c.stores(t, c.connect(t, 0)) {
		info, err := js.StreamInfo(store)
		if err != nil {
			t.Fatalf("read %s: %v", store, err)
		}
		config, changed := info.Config, false
		if config.Replicas >= 3 {
			config.Replicas, changed = 2, true
		}
		switch store {
		case "KV_" + bus.MergeStateBucket:
			config.MaxAge, changed = time.Hour, true
		case "KV_" + bus.SessionBucket:
			config.MaxAge, changed = 90*time.Minute, true
		}
		if !changed {
			continue
		}
		if _, err := js.UpdateStream(&config); err != nil {
			t.Fatalf("set %s back: %v", store, err)
		}
		did = append(did, fmt.Sprintf("the admin set %s to %d copies and a maximum age of %s", store, config.Replicas, config.MaxAge))
	}
	return did
}

func (c *cluster) fillStart(t testing.TB) []string {
	t.Helper()
	did := c.fillApplied(t)
	conn := c.connect(t, 0)
	did = append(did, c.remove(t, slices.DeleteFunc(c.stores(t, conn), func(store string) bool { return slices.Contains(startStores, store) })...))
	if held := c.stores(t, conn); !slices.Equal(held, startStores) {
		t.Fatalf("the start hub holds %v, not %v", held, startStores)
	}
	return did
}

func (c *cluster) remove(t testing.TB, stores ...string) string {
	t.Helper()
	js, conn := c.jetStream(t), c.connect(t, 0)
	for _, store := range stores {
		if err := js.DeleteStream(store); err != nil {
			t.Fatalf("delete %s: %v", store, err)
		}
	}
	testwait.UntilPolling(t, poll, fmt.Sprintf("%v gone", stores), func() ([]string, bool) {
		held := c.stores(t, conn)
		return held, !slices.ContainsFunc(stores, func(store string) bool { return slices.Contains(held, store) })
	})
	return "the admin deleted " + strings.Join(stores, ", ")
}
