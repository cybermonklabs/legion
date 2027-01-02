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

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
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
	// A listener serves no role, and so never gets ready, while the stores of the role groups stand without records.
	for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
		written, err := rolestore.CreateGroup(ctx, conn, key, roles.Group{Side: roles.GroupListener})
		if err = errors.Join(err, written.CopyError); err != nil {
			t.Fatalf("write the first record of %s: %v", key, err)
		}
	}
	c.did("the admin wrote the first records of both role groups, as a run with first:%s does", bus.RoleGroupsBucket)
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
		return fmt.Sprintf("the hub lacks %v; its output ends:\n%s", lacks, processhub.LastLines(s.Output.String(), 20)), len(lacks) == 0 && l.serves(t, s)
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

func (c *cluster) put(t testing.TB, bucket, key, value string) {
	t.Helper()
	js := c.jetStream(t)
	ask(t, c, "put "+key+" in "+bucket, func(ctx context.Context) (*nats.PubAck, error) {
		return js.Publish("$KV."+bucket+"."+key, []byte(value), nats.Context(ctx))
	})
}

func (c *cluster) markPrivateProjectsSynced(t testing.TB) {
	t.Helper()
	c.put(t, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, time.Now().UTC().Format(time.RFC3339Nano))
	c.did("the admin put %s in %s", bus.PrivateProjectsSyncedKey, bus.PrivateProjectsBucket)
}

func (c *cluster) lowerSettings(t testing.TB) {
	t.Helper()
	js := c.jetStream(t)
	for _, store := range c.stores(t, c.connect(t, 0)) {
		info := ask(t, c, "read "+store, func(ctx context.Context) (*nats.StreamInfo, error) {
			return js.StreamInfo(store, nats.Context(ctx))
		})
		config := info.Config
		config.Replicas = min(config.Replicas, 2)
		if age, lowered := loweredAges[store]; lowered {
			config.MaxAge = age
		}
		if config.Replicas == info.Config.Replicas && config.MaxAge == info.Config.MaxAge {
			continue
		}
		ask(t, c, "lower the settings of "+store, func(ctx context.Context) (*nats.StreamInfo, error) {
			return js.UpdateStream(&config, nats.Context(ctx))
		})
		c.did("the admin set %s to %d copies and a maximum age of %s", store, config.Replicas, config.MaxAge)
	}
}

func (c *cluster) runMakers(t testing.TB) {
	t.Helper()
	c.bucketsCreate(t)
	c.applyTable(t)
	c.runSessionListener(t)
}

func (c *cluster) makeLastSeen(t testing.TB) {
	t.Helper()
	conn, js := c.connect(t, 0), c.jetStream(t)
	ask(t, c, "make the "+bus.LastSeenBucket+" bucket", func(ctx context.Context) (bus.KeyValue, error) {
		return bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{
			Bucket:   bus.LastSeenBucket,
			History:  1,
			TTL:      4*time.Hour + 15*time.Minute,
			Storage:  nats.FileStorage,
			Replicas: 3,
		})
	})
	c.did("the admin made %s, as the hub's deploy does", bus.LastSeenBucket)
}

func (c *cluster) fillFull(t testing.TB, p process) {
	t.Helper()
	c.runMakers(t)
	c.makeLastSeen(t)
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
		ask(t, c, "delete "+store, func(ctx context.Context) (string, error) {
			err := js.DeleteStream(store, nats.Context(ctx))
			if errors.Is(err, nats.ErrStreamNotFound) {
				err = nil
			}
			return store, err
		})
	}
	testwait.UntilPolling(t, poll, fmt.Sprintf("%v gone", stores), func() ([]string, bool) {
		held := c.stores(t, conn)
		return held, !slices.ContainsFunc(stores, func(store string) bool { return slices.Contains(held, store) })
	})
	c.did("the admin deleted %s", strings.Join(stores, ", "))
}

const treesGrant = "the tree's natsgrant"

func grantSource(p process) string {
	held := filepath.Join("testdata", "grants")
	if _, err := os.Stat(held); errors.Is(err, fs.ErrNotExist) {
		return treesGrant
	}
	return filepath.Join(held, p.machineID+".json")
}

func grantOf(t testing.TB, p process) natsgrant.Permissions {
	t.Helper()
	path := grantSource(p)
	if path == treesGrant {
		grant, err := natsgrant.ListenerEntry(p.kind, p.machineID, natslayout.StoreAccountWords(), true, nil)
		if err != nil {
			t.Fatalf("build the grant of %s: %v", p.name, err)
		}
		return grant
	}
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

func storeOf(subject string) string {
	tokens := strings.Split(subject, ".")
	if len(tokens) > 1 {
		switch tokens[0] {
		case "$KV":
			return "KV_" + tokens[1]
		case "$O":
			return "OBJ_" + tokens[1]
		}
	}
	for _, token := range tokens {
		if strings.HasPrefix(token, "KV_") || strings.HasPrefix(token, "OBJ_") || strings.HasPrefix(token, "ENVOY_") {
			return token
		}
	}
	return ""
}

func less(grant natsgrant.Permissions) natsgrant.Permissions {
	ofAnother := func(subject string) bool {
		store := storeOf(subject)
		return store != "" && !slices.Contains(reducedGrantStores, store)
	}
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), ofAnother)
	grant.Subscribe = slices.DeleteFunc(slices.Clone(grant.Subscribe), ofAnother)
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

func TestAReducedGrantLosesOnlyItsStores(t *testing.T) {
	calls := func(store string) []string {
		return []string{
			streamRequests + "INFO." + store, streamRequests + "CREATE." + store, streamRequests + "MSG.GET." + store,
			consumerRequests + "CREATE." + store + ".d", "$JS.API.DIRECT.GET." + store + ".k", "$KV." + strings.TrimPrefix(store, "KV_") + ".k",
			"$O." + strings.TrimPrefix(store, "OBJ_") + ".k",
		}
	}
	admits := func(subjects []string, subject string) bool {
		return slices.ContainsFunc(subjects, func(allowed string) bool { return server.SubjectsCollide(allowed, subject) })
	}
	lost := []string{"ENVOY_CI_COPIES", "ENVOY_CI_RECEIPTS", "KV_envoy_known_sessions", "KV_envoy_merge_state", "KV_envoy_private_projects", "KV_envoy_webhook_redelivery", "KV_legion_agents", "OBJ_storeaudit"}
	for _, p := range processes() {
		grant := grantOf(t, p)
		grant.Publish = slices.Concat(grant.Publish, calls("OBJ_storeaudit"))
		grant.Subscribe = slices.Concat(grant.Subscribe, calls("OBJ_storeaudit"))
		reduced := less(grant)
		taken := 0
		for _, store := range lost {
			for _, subject := range calls(store) {
				if admits(grant.Publish, subject) {
					taken++
				}
				if admits(reduced.Publish, subject) || admits(reduced.Subscribe, subject) {
					t.Errorf("%s: the reduced grant still admits %s", p.name, subject)
				}
			}
		}
		if taken == 0 {
			t.Errorf("%s: the grant admits no call on %v, so the reduced grant takes nothing out", p.name, lost)
		}
		for _, store := range reducedGrantStores {
			for _, subject := range calls(store) {
				if admits(grant.Publish, subject) && !admits(reduced.Publish, subject) {
					t.Errorf("%s: the reduced grant lost %s, on a store that it keeps", p.name, subject)
				}
			}
		}
		for _, subject := range grant.Subscribe {
			if server.SubjectsCollide(subject, rigInbox+".>") {
				t.Errorf("%s may subscribe %s, which a reply to the rig matches", p.name, subject)
			}
		}
	}
}
