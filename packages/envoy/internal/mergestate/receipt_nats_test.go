package mergestate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// openAsEarlierBuilds is Open as every build before per-message TTLs ran it, word for word
// (cybermonklabs/legion main at 788781d30c6, packages/envoy/internal/mergestate/bound.go:96-114):
// the bucket's open (bus.EnsureKeyValue, whose raise of a bucket found with fewer copies writes
// back the stream's configuration with only its replicas changed) and, when the bucket carries an
// age, an update that writes back the stream's configuration with only that age cleared.
func openAsEarlierBuilds(ctx context.Context, client Connection, replicas int) error {
	_, err := bus.EnsureKeyValue(ctx, client.Connection(), client.JS(), &nats.KeyValueConfig{
		Bucket: bus.MergeStateBucket, Replicas: replicas, Storage: nats.FileStorage,
	})
	if err != nil {
		return err
	}
	info, err := client.JS().StreamInfo("KV_"+bus.MergeStateBucket, nats.Context(ctx))
	if err != nil {
		return fmt.Errorf("read merge-state retention: %w", err)
	}
	if info.Config.MaxAge != 0 {
		config := info.Config
		config.MaxAge = 0
		_, err = client.JS().UpdateStream(&config, nats.Context(ctx))
	}
	return err
}

const mergeStateStream = "KV_" + bus.MergeStateBucket

// connectMergeState is a connection of its own to url, which no client owns, as a listener's
// start opens the bucket on one.
func connectMergeState(t *testing.T, url string) mergeConnection {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return mergeConnection{conn, js}
}

func mergeStateInfo(t *testing.T, client mergeConnection) *nats.StreamInfo {
	t.Helper()
	info, err := client.js.StreamInfo(mergeStateStream)
	if err != nil {
		t.Fatalf("read %s: %v", mergeStateStream, err)
	}
	return info
}

// A listener that finds no merge-state bucket creates it with per-message TTLs in its one create,
// and a later start finds it so and writes nothing.
func TestOpenCreatesTheBucketWithMessageTTLsInItsOneCreate(t *testing.T) {
	url := testnats.URL(t)
	client := connectMergeState(t, url)
	writes := testnats.WatchStreamWrites(t, url)
	if err := Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	if got, want := writes.Take(t), []string{"$JS.API.STREAM.CREATE." + mergeStateStream}; !slices.Equal(got, want) {
		t.Fatalf("the first open wrote %v, want %v", got, want)
	}
	if info := mergeStateInfo(t, client); !info.Config.AllowMsgTTL || info.Config.MaxAge != 0 {
		t.Fatalf("the bucket's create gave it allow_msg_ttl %t and max age %s, want true and none", info.Config.AllowMsgTTL, info.Config.MaxAge)
	}
	if err := Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	if got := writes.Take(t); len(got) != 0 {
		t.Fatalf("the second open wrote %v, want nothing", got)
	}
	t.Logf("server=%s create: allow_msg_ttl=true in one STREAM.CREATE; second open: no write", client.conn.ConnectedServerVersion())
}

// A bucket an earlier build made has no per-message TTLs. The first open of this build gives it
// them in one update of the same stream, which keeps its records where they are, and a later open
// writes nothing.
func TestOpenGivesAnEarlierBuildsBucketMessageTTLsInOneUpdateInPlace(t *testing.T) {
	url := testnats.URL(t)
	client := connectMergeState(t, url)
	if err := openAsEarlierBuilds(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	earlier := mergeStateInfo(t, client)
	if earlier.Config.AllowMsgTTL {
		t.Fatal("UNKNOWN: the earlier build's open made a bucket with per-message TTLs")
	}
	bucket := &Bound{Client: client}
	record := []byte(`{"owner":"cybermonklabs","repo":"legion","number":"6058","owed":true,"owed_seq":7}`)
	revision, err := bucket.Create(Key(testPR), record)
	if err != nil {
		t.Fatal(err)
	}
	writes := testnats.WatchStreamWrites(t, url)
	if err := Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	if got, want := writes.Take(t), []string{"$JS.API.STREAM.UPDATE." + mergeStateStream}; !slices.Equal(got, want) {
		t.Fatalf("this build's first open of the earlier bucket wrote %v, want %v", got, want)
	}
	migrated := mergeStateInfo(t, client)
	if !migrated.Config.AllowMsgTTL || migrated.Config.MaxAge != 0 || !migrated.Created.Equal(earlier.Created) {
		t.Fatalf("the update left allow_msg_ttl %t, max age %s and the stream created at %s, want true, none and the earlier stream's %s",
			migrated.Config.AllowMsgTTL, migrated.Config.MaxAge, migrated.Created, earlier.Created)
	}
	value, kept, err := bucket.Get(Key(testPR))
	if err != nil || kept != revision || string(value) != string(record) {
		t.Fatalf("the update left the record %s at revision %d (%v), want %s at revision %d", value, kept, err, record, revision)
	}
	if err := Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	if got := writes.Take(t); len(got) != 0 {
		t.Fatalf("the second open wrote %v, want nothing", got)
	}
	t.Logf("server=%s earlier bucket: one STREAM.UPDATE turned allow_msg_ttl on, stream created %s kept, record revision %d kept; second open: no write",
		client.conn.ConnectedServerVersion(), migrated.Created.Format(time.RFC3339Nano), revision)
}

// An earlier build's open of a bucket that has per-message TTLs leaves them on: each update it can
// send writes back the configuration it read. Here the bucket carries an age, so the earlier open
// sends its update, and a cluster's earlier open raises the bucket's copies. The control is an
// update that does turn them off, which the server refuses.
func TestAnEarlierBuildsOpenLeavesMessageTTLsOn(t *testing.T) {
	t.Run("the age update", func(t *testing.T) {
		client := connectMergeState(t, testnats.URL(t))
		if err := Open(t.Context(), client, 1); err != nil {
			t.Fatal(err)
		}
		aged := mergeStateInfo(t, client).Config
		if !aged.AllowMsgTTL {
			t.Fatal("UNKNOWN: this build's open made a bucket without per-message TTLs")
		}
		aged.MaxAge = time.Hour
		if _, err := client.js.UpdateStream(&aged); err != nil {
			t.Fatalf("give the bucket an age: %v", err)
		}
		if err := openAsEarlierBuilds(t.Context(), client, 1); err != nil {
			t.Fatalf("the earlier build's open of a bucket with per-message TTLs: %v", err)
		}
		if info := mergeStateInfo(t, client); !info.Config.AllowMsgTTL || info.Config.MaxAge != 0 {
			t.Fatalf("the earlier build's update left allow_msg_ttl %t and max age %s, want true and none", info.Config.AllowMsgTTL, info.Config.MaxAge)
		}
		off := mergeStateInfo(t, client).Config
		off.AllowMsgTTL = false
		_, err := client.js.UpdateStream(&off)
		if err == nil || !strings.Contains(err.Error(), "message TTL status can not be disabled") {
			t.Fatalf("an update that turns per-message TTLs off answered %v, want the server's refusal", err)
		}
		if info := mergeStateInfo(t, client); !info.Config.AllowMsgTTL {
			t.Fatal("the refused update turned per-message TTLs off")
		}
		t.Logf("server=%s earlier open's age update: allow_msg_ttl stays true; control refused: %v", client.conn.ConnectedServerVersion(), err)
	})
	t.Run("the copies' raise", func(t *testing.T) {
		cluster := testnats.StartCluster(t, 3)
		client := connectMergeState(t, cluster.URL())
		if err := Open(t.Context(), client, 1); err != nil {
			t.Fatal(err)
		}
		if info := mergeStateInfo(t, client); !info.Config.AllowMsgTTL || info.Config.Replicas != 1 {
			t.Fatalf("UNKNOWN: this build's open made allow_msg_ttl %t at %d copies, want true at 1", info.Config.AllowMsgTTL, info.Config.Replicas)
		}
		if err := openAsEarlierBuilds(t.Context(), client, 3); err != nil {
			t.Fatalf("the earlier build's raise of a bucket with per-message TTLs: %v", err)
		}
		info := mergeStateInfo(t, client)
		if !info.Config.AllowMsgTTL || info.Config.Replicas != 3 {
			t.Fatalf("the earlier build's raise left allow_msg_ttl %t at %d copies, want true at 3", info.Config.AllowMsgTTL, info.Config.Replicas)
		}
		t.Logf("server=%s earlier open's raise to 3 copies: allow_msg_ttl stays true", client.conn.ConnectedServerVersion())
	})
}

// A delivery's receipt goes to the bucket with a Nats-TTL of 73 hours, and the bucket removes a
// message with a Nats-TTL once that much time has passed since its write and not before. Seventy
// three hours cannot be waited out, so the removal is read on a lifetime of two seconds, written as
// a receipt is written, on the bucket Open made.
func TestAReceiptExpiresAfterItsLifetimeAndNotBefore(t *testing.T) {
	client := connectMergeState(t, testnats.URL(t))
	if err := Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	listener := &Listener{Bucket: &Bound{Client: client}, Subscribers: staticSubscribers{testPR: {"s1"}}}
	if err := listener.Observe(t.Context(), "guid-lifetime", "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
		t.Fatal(err)
	}
	receipt, err := client.js.GetLastMsg(mergeStateStream, "$KV."+bus.MergeStateBucket+".receipt.guid-lifetime")
	if err != nil {
		t.Fatalf("the synchronize left no receipt: %v", err)
	}
	if got := receipt.Header.Get(nats.MsgTTLHdr); got != "73h0m0s" {
		t.Fatalf("the receipt carries %s %q, want 73h0m0s", nats.MsgTTLHdr, got)
	}
	kv, err := client.js.KeyValue(bus.MergeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	const lifetime = 2 * time.Second
	key := "receipt.lifetime-control"
	msg := nats.NewMsg("$KV." + bus.MergeStateBucket + "." + key)
	msg.Data = []byte(`{"at":0}`)
	sent := time.Now()
	if _, err := client.js.PublishMsg(msg, nats.MsgTTL(lifetime)); err != nil {
		t.Fatalf("write a message with a %s Nats-TTL: %v", lifetime, err)
	}
	var lastSeen, goneAt time.Time
	for deadline := sent.Add(lifetime + 10*time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		_, err := kv.Get(key)
		read := time.Now()
		if err == nil {
			lastSeen = read
			continue
		}
		if !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatal(err)
		}
		goneAt = read
		break
	}
	t.Logf("server=%s receipt Nats-TTL=%s; control lifetime=%s last_present=%s gone=%s after its write",
		client.conn.ConnectedServerVersion(), receipt.Header.Get(nats.MsgTTLHdr), lifetime, lastSeen.Sub(sent), goneAt.Sub(sent))
	if goneAt.IsZero() {
		t.Fatalf("the message with a %s Nats-TTL is still there %s after its write", lifetime, time.Since(sent))
	}
	if gone := goneAt.Sub(sent); gone < lifetime || lastSeen.Sub(sent) < lifetime-250*time.Millisecond {
		t.Fatalf("the message with a %s Nats-TTL was last read %s and gone %s after its write, want it read until %s and gone no sooner than %s",
			lifetime, lastSeen.Sub(sent), gone, lifetime-250*time.Millisecond, lifetime)
	}
}

// A receipt is never kept without its lifetime: a bucket without per-message TTLs refuses a write
// that carries a Nats-TTL, so a receipt there is an error that fails its delivery, and no receipt
// outlives its 73 hours.
func TestABucketWithoutMessageTTLsRefusesAReceipt(t *testing.T) {
	client := connectMergeState(t, testnats.URL(t))
	if err := openAsEarlierBuilds(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	msg := nats.NewMsg("$KV." + bus.MergeStateBucket + ".receipt.refused")
	msg.Data = []byte(`{"at":0}`)
	_, err := client.js.PublishMsg(msg, nats.MsgTTL(receiptTTLForControl))
	if err == nil {
		t.Fatal("a bucket without per-message TTLs took a write with a Nats-TTL")
	}
	if _, getErr := client.js.GetLastMsg(mergeStateStream, msg.Subject); getErr == nil {
		t.Fatal("the refused write is in the bucket")
	}
	t.Logf("server=%s a Nats-TTL write to a bucket without allow_msg_ttl: %v", client.conn.ConnectedServerVersion(), err)
}

// receiptTTLForControl is the lifetime the refusal control writes with, a receipt's.
const receiptTTLForControl = 73 * time.Hour
