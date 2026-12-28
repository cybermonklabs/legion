package storeaudit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func (c *cluster) did(format string, args ...any) {
	c.fill = append(c.fill, fmt.Sprintf(format, args...))
}

func (c *cluster) bucketsCreate(t testing.TB) {
	t.Helper()
	seed := filepath.Join(t.TempDir(), "admin.seed")
	if err := os.WriteFile(seed, []byte(c.admin.seed), 0o600); err != nil {
		t.Fatal(err)
	}
	program := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: filepath.Join(moduleRoot, "infra"), Target: "./cmd/envoy-infra"})
	cmd := exec.CommandContext(testwait.Context(t), program, "buckets", "create", "--nats", c.URLs[0], "--inbox-prefix", rigInbox, "--replicas", "3")
	cmd.Env = []string{"NATS_NKEY_SEED_FILE=" + seed, "HOME=" + t.TempDir()}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", cmd, err, out)
	}
	c.did("envoy-infra buckets create --replicas 3")
}

func (c *cluster) applyTable(t testing.TB) {
	t.Helper()
	conn, ctx := c.connect(t, 0), testwait.Context(t)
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
	c.did("the table's Apply: %v", changes)
}

func (c *cluster) runSessionListener(t testing.TB) {
	t.Helper()
	l := c.prepare(t, sessionListener())
	rec := c.listen(t)
	c.startCallout(t, l, "")
	s := l.start(t, "the session listener, which makes its stores")
	admin := c.connect(t, 0)
	testwait.UntilPolling(t, poll, "the session listener to serve and hold each of its buckets", func() (string, bool) {
		if s.exited() {
			t.Fatalf("the session listener ended before it served:\n%s", s.Output.String())
		}
		held := c.stores(t, admin)
		lacks := slices.DeleteFunc(bus.ListenerBuckets(), func(bucket string) bool { return slices.Contains(held, "KV_"+bucket) })
		return fmt.Sprintf("the hub lacks %v; its output ends:\n%s", lacks, lastLines(s.Output.String(), 20)), len(lacks) == 0 && l.serves(t, s)
	})
	s.stop(t)
	c.StopCallout(t)
	heard := rec.read(t, l.process.user())
	if len(heard.faults) > 0 {
		t.Fatalf("the records of the fill of %s: %v", c.account, heard.faults)
	}
	c.fillWrites = heard.writes
	c.did("a start of the session listener with %v", l.process.settings)
}

func (c *cluster) markPrivateProjectsSynced(t testing.TB) {
	t.Helper()
	bucket, err := c.jetStream(t).KeyValue(bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.PrivateProjectsBucket, err)
	}
	if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
		t.Fatalf("mark %s synced: %v", bus.PrivateProjectsBucket, err)
	}
	c.did("the admin put %s in %s", bus.PrivateProjectsSyncedKey, bus.PrivateProjectsBucket)
}

func (c *cluster) lowerSettings(t testing.TB) {
	t.Helper()
	js := c.jetStream(t)
	for _, store := range c.stores(t, c.connect(t, 0)) {
		info, err := js.StreamInfo(store)
		if err != nil {
			t.Fatalf("read %s: %v", store, err)
		}
		config := info.Config
		config.Replicas = min(config.Replicas, 2)
		if age, lowered := loweredAges[store]; lowered {
			config.MaxAge = age
		}
		if config.Replicas == info.Config.Replicas && config.MaxAge == info.Config.MaxAge {
			continue
		}
		if _, err := js.UpdateStream(&config); err != nil {
			t.Fatalf("lower the settings of %s: %v", store, err)
		}
		c.did("the admin set %s to %d copies and a maximum age of %s", store, config.Replicas, config.MaxAge)
	}
}

func (c *cluster) runMakers(t testing.TB) {
	t.Helper()
	c.bucketsCreate(t)
	c.applyTable(t)
	c.runSessionListener(t)
}

func (c *cluster) fillFull(t testing.TB, p process) {
	t.Helper()
	c.runMakers(t)
	c.lowerSettings(t)
	if p.binary == listenerBinary {
		c.markPrivateProjectsSynced(t)
	}
}

func (c *cluster) fillStart(t testing.TB) {
	t.Helper()
	c.runMakers(t)
	conn := c.connect(t, 0)
	c.remove(t, slices.DeleteFunc(c.stores(t, conn), func(store string) bool { return slices.Contains(startStores, store) })...)
	if held := c.stores(t, conn); !slices.Equal(held, startStores) {
		t.Fatalf("the start hub holds %v, not %v", held, startStores)
	}
}

func (c *cluster) remove(t testing.TB, stores ...string) {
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
	c.did("the admin deleted %s", strings.Join(stores, ", "))
}

func grantOf(t testing.TB, p process) natsgrant.Permissions {
	t.Helper()
	held := filepath.Join("testdata", "grants")
	if _, err := os.Stat(held); errors.Is(err, fs.ErrNotExist) {
		grant, extra := natsgrant.Dispatch(p.machineID), natsgrant.PrivateProjectsWrite()
		if p.kind == "webhook-listener" {
			grant, extra = natsgrant.WebhookListener(p.machineID), natsgrant.PrivateProjectsRead()
		}
		grant.Publish = slices.Concat(grant.Publish, extra)
		return grant
	}
	path := filepath.Join(held, p.machineID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the grant of %s: %v", p.name, err)
	}
	var grant natsgrant.Permissions
	if err := json.Unmarshal(raw, &grant); err != nil {
		t.Fatalf("read the grant %s: %v", path, err)
	}
	return grant
}

func beyondTheStart() []string {
	var stores []string
	for _, declared := range topology.Declared() {
		stores = append(stores, declared.Name())
	}
	for _, bucket := range slices.Concat(bus.CopiedBuckets(), bus.ListenerBuckets()) {
		stores = append(stores, "KV_"+bucket)
	}
	slices.Sort(stores)
	return slices.DeleteFunc(slices.Compact(stores), func(store string) bool { return slices.Contains(startStores, store) })
}

func less(grant natsgrant.Permissions, stores []string) natsgrant.Permissions {
	names := func(subject string) bool {
		return slices.ContainsFunc(strings.Split(subject, "."), func(token string) bool {
			return slices.Contains(stores, token) || slices.Contains(stores, "KV_"+token)
		})
	}
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), names)
	grant.Subscribe = slices.DeleteFunc(slices.Clone(grant.Subscribe), names)
	return grant
}

func writeGrant(t testing.TB, p process, grant natsgrant.Permissions) string {
	t.Helper()
	if len(grant.Publish) == 0 || len(grant.Subscribe) == 0 {
		t.Fatalf("the grant of %s has a side that lists nothing, which allows every subject: %+v", p.name, grant)
	}
	raw, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, p.kind+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
