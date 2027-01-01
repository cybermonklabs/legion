package mergestate

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

func noEnvironment(string) (string, bool) { return "", false }

func operatorMade(name string) (string, bool) {
	if name == bus.StreamsOperatorMadeEnvVar {
		return "1", true
	}
	return "", false
}

func mergeStateRow(t *testing.T) []topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == mergeStateStream {
			return []topology.Store{store}
		}
	}
	t.Fatalf("topology.Declared() holds no row of %s", mergeStateStream)
	return nil
}

func connect(t *testing.T, url string, environment func(string) (string, bool)) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{url}, bus.WithEnvironment(environment))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

// The topology table's merge-state row and Open make the same bucket but for its byte limit, which
// Open leaves unset. Over the row applied on a three-member hub, Open at the deployment's three
// copies sends no stream create or update. Over the bucket Open made at one copy, as the webhook
// listener makes it, the apply raises the copies and sets the table's stamps and the limit, since the
// bucket refuses a new record when it is full and holds none.
func TestApplyAndOpenAgreeOnTheMergeStateBucket(t *testing.T) {
	t.Parallel()
	t.Run("the row applied, then Open", func(t *testing.T) {
		cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
		url := cluster.Servers[0].URL()
		conn := testnats.Connect(t, url)
		t.Cleanup(conn.Close)
		if _, err := reconcile.Apply(testwait.Context(t), conn, mergeStateRow(t), reconcile.Options{MakeMissing: true}); err != nil {
			t.Fatalf("apply the row of %s: %v", mergeStateStream, err)
		}
		cluster.AwaitStream(t, mergeStateStream, "$KV."+bus.MergeStateBucket+".topology-settled")
		writes := testnats.WatchStreamWrites(t, url)
		if err := Open(testwait.Context(t), connect(t, url, noEnvironment), 3); err != nil {
			t.Fatalf("Open over the applied row: %v", err)
		}
		if got := writes.Take(t); len(got) > 0 {
			t.Fatalf("Open over the applied row sent %v, want no stream create or update", got)
		}
	})
	t.Run("Open at one copy, then the row applied", func(t *testing.T) {
		cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
		url := cluster.Servers[0].URL()
		if err := Open(testwait.Context(t), connect(t, url, noEnvironment), 1); err != nil {
			t.Fatalf("Open on an empty hub: %v", err)
		}
		conn := testnats.Connect(t, url)
		t.Cleanup(conn.Close)
		row := mergeStateRow(t)
		changes, err := reconcile.Apply(testwait.Context(t), conn, row, reconcile.Options{MakeMissing: true})
		if err != nil {
			t.Fatalf("apply the row of %s over the bucket Open made: %v", mergeStateStream, err)
		}
		limit := reconcile.Change{Stream: mergeStateStream, Field: "max_bytes", From: "-1", To: strconv.FormatInt(row[0].Config().MaxBytes, 10)}
		if !slices.Contains(changes, limit) {
			t.Fatalf("the apply over the bucket Open made returned %v, want its first byte limit set: %v", changes, limit)
		}
		var fields []string
		for _, change := range changes {
			fields = append(fields, change.Stream+" "+change.Field)
		}
		if want := []string{mergeStateStream + " num_replicas", mergeStateStream + " max_bytes", mergeStateStream + " metadata.envoy.topology.inputs", mergeStateStream + " metadata.envoy.topology.version"}; !slices.Equal(fields, want) {
			t.Fatalf("the apply over the bucket Open made returned %v, want the copies raised and the limit and the table's stamps set alone", changes)
		}
	})
}

// With StreamsOperatorMadeEnvVar set, Open sends no update of a merge-state bucket that carries an
// age: the bucket keeps the age its maker gave it. With the variable unset, Open sets the age to
// none with one update.
func TestOpenSendsNoAgeUpdateWhenStreamsAreOperatorMade(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.MergeStateBucket, Storage: nats.FileStorage, TTL: time.Hour}); err != nil {
		t.Fatalf("make %s with an age: %v", mergeStateStream, err)
	}
	age := func() time.Duration {
		t.Helper()
		info, err := js.StreamInfo(mergeStateStream)
		if err != nil {
			t.Fatalf("read %s: %v", mergeStateStream, err)
		}
		return info.Config.MaxAge
	}
	writes := testnats.WatchStreamWrites(t, url)

	if err := Open(testwait.Context(t), connect(t, url, operatorMade), 1); err != nil {
		t.Fatalf("Open with the variable set: %v", err)
	}
	if got := writes.Take(t); len(got) > 0 {
		t.Fatalf("Open with the variable set sent %v, want no stream write", got)
	}
	if got := age(); got != time.Hour {
		t.Fatalf("after Open with the variable set %s has the age %s, want the hour its maker gave it", mergeStateStream, got)
	}

	if err := Open(testwait.Context(t), connect(t, url, noEnvironment), 1); err != nil {
		t.Fatalf("Open with the variable unset: %v", err)
	}
	if got, want := writes.Take(t), []string{"$JS.API.STREAM.UPDATE." + mergeStateStream}; len(got) != 1 || got[0] != want[0] {
		t.Fatalf("Open with the variable unset sent %v, want %v", got, want)
	}
	if got := age(); got != 0 {
		t.Fatalf("after Open with the variable unset %s has the age %s, want none", mergeStateStream, got)
	}
}
