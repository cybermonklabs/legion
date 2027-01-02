// Package rolestoretest makes the stores of the role service on real servers, and writes into them what
// other programs write there. Each connection that it takes may do everything.
package rolestoretest

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const projectsStream = "KV_" + bus.PrivateProjectsBucket

// Buckets are the buckets that rolestore.Open wants. The stream of each has KV_ before its name.
func Buckets() []string {
	return []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleOutcomesBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket,
		native.PresenceBucket, bus.PrivateProjectsBucket,
	}
}

// Configs are the streams of all stores, as the provisioning has to make them.
func Configs() map[string]nats.StreamConfig {
	configs := map[string]nats.StreamConfig{
		bus.Stream: {
			Subjects: append(bus.StreamCarriedSubjects(), bus.RoleNoticeSubjects),
			MaxAge:   72 * time.Hour, Duplicates: 72 * time.Hour,
		},
	}
	for n := range topology.RoleMailStreams {
		configs[n.Name()] = nats.StreamConfig{
			Subjects: []string{n.Prefix() + ">"}, MaxMsgsPerSubject: 1, Discard: nats.DiscardNew, DiscardNewPerSubject: true, AllowDirect: true,
			Metadata: n.Metadata(),
		}
	}
	for _, bucket := range Buckets() {
		config := nats.StreamConfig{
			Subjects: []string{"$KV." + bucket + ".>"}, MaxMsgsPerSubject: 1, Discard: nats.DiscardNew, AllowDirect: true,
		}
		switch bucket {
		case bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket:
			config.MaxMsgsPerSubject = rolestore.KeptValues
		case bus.RoleOutcomesBucket:
			config.MaxAge = rolelease.CopyAge
		case bus.PrivateProjectsBucket:
			config.AllowRollup = true
		}
		configs["KV_"+bucket] = config
	}
	for name, config := range configs {
		config.Name = name
		configs[name] = config
	}
	return configs
}

// Make makes one stream with a copy on each server. It gets an identity that no stream had before, as each
// provisioning and each restore gives it.
func Make(t testing.TB, cluster *testnats.Cluster, conn *nats.Conn, config nats.StreamConfig) {
	t.Helper()
	config.Replicas = len(cluster.Servers)
	config.Metadata = withIdentity(config.Metadata)
	testnats.CreateStreamOn(t, conn, config)
	testnats.AwaitStreamCopies(t, jetStream(t, conn), config.Name, config.Replicas)
	awaitWriters(t, cluster, config)
}

func withIdentity(metadata map[string]string) map[string]string {
	named := maps.Clone(metadata)
	if named == nil {
		named = map[string]string{}
	}
	named[bus.StreamIDMetadataKey] = id.New()
	return named
}

// awaitWriters returns once each server passes a write to the stream on. A server that does not know of a
// new stream yet answers a write with "no responders".
func awaitWriters(t testing.TB, cluster *testnats.Cluster, config nats.StreamConfig) {
	t.Helper()
	for _, subject := range config.Subjects {
		cluster.AwaitInterest(t, subject)
	}
}

// Provision makes every store that rolestore.Open wants, and the stream of the notices. The groups have no
// record, the private projects no list and the presences no writer yet: Serve, Private and WriterBack write them.
func Provision(t testing.TB, cluster *testnats.Cluster, conn *nats.Conn) {
	t.Helper()
	for _, config := range Configs() {
		Make(t, cluster, conn, config)
	}
}

// ProvisionOn makes, on one server whose groups have no record yet, each store of Configs that is missing,
// and leaves both groups to the listeners, as a deployment stands before it moves a group.
func ProvisionOn(js nats.JetStreamContext) error {
	for name, config := range Configs() {
		switch _, err := js.StreamInfo(name); {
		case err == nil:
			continue
		case !errors.Is(err, nats.ErrStreamNotFound):
			return fmt.Errorf("read stream %s: %w", name, err)
		}
		config.Metadata = withIdentity(config.Metadata)
		if _, err := js.AddStream(&config); err != nil {
			return fmt.Errorf("make stream %s: %w", name, err)
		}
	}
	for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
		value, err := roles.EncodeGroup(key, roles.Group{Side: roles.GroupListener, Number: 1})
		if err != nil {
			return err
		}
		for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
			if _, err := js.PublishMsg(&nats.Msg{
				Subject: "$KV." + bucket + "." + key, Data: value,
				Header: nats.Header{nats.ExpectedLastSubjSeqHdr: {"0"}},
			}); err != nil {
				return fmt.Errorf("write role group %s into bucket %s: %w", key, bucket, err)
			}
		}
	}
	return nil
}

// ProvisionMissing makes each of those stores that the servers lack.
func ProvisionMissing(t testing.TB, cluster *testnats.Cluster, conn *nats.Conn) {
	t.Helper()
	js := jetStream(t, conn)
	for name, config := range Configs() {
		switch _, err := js.StreamInfo(name); {
		case errors.Is(err, nats.ErrStreamNotFound):
			Make(t, cluster, conn, config)
		case err != nil:
			t.Fatalf("read the stream %s: %v", name, err)
		}
	}
}

// Lose deletes a stream and makes it again, empty.
func Lose(t testing.TB, cluster *testnats.Cluster, conn *nats.Conn, stream string) {
	t.Helper()
	Delete(t, conn, stream)
	Make(t, cluster, conn, Configs()[stream])
}

// SetBack puts an old copy in the place of a stream, with an identity of its own, as a restore does.
func SetBack(t testing.TB, cluster *testnats.Cluster, conn *nats.Conn, stream string, old testnats.StreamSnapshot) {
	t.Helper()
	Delete(t, conn, stream)
	members := make([]*nats.Conn, len(cluster.Servers))
	for i, server := range cluster.Servers {
		members[i] = testnats.Connect(t, server.URL())
		defer members[i].Close()
	}
	if err := testnats.RestoreStream(testwait.Context(t), conn, stream, old, members...); err != nil {
		t.Fatal(err)
	}
	js := jetStream(t, conn)
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	info.Config.Metadata[bus.StreamIDMetadataKey] = id.New()
	if _, err := js.UpdateStream(&info.Config); err != nil {
		t.Fatal(err)
	}
	testnats.AwaitStreamCopies(t, js, stream, info.Config.Replicas)
	awaitWriters(t, cluster, info.Config)
}

// Delete deletes a stream.
func Delete(t testing.TB, conn *nats.Conn, stream string) {
	t.Helper()
	if err := jetStream(t, conn).DeleteStream(stream); err != nil {
		t.Fatalf("delete stream %s: %v", stream, err)
	}
}

// Put writes a record as it is, in place of the newest one.
func Put(t testing.TB, conn *nats.Conn, bucket, key string, value []byte) {
	t.Helper()
	if err := put(t, conn, bucket, key, value); err != nil {
		t.Fatalf("write %s of bucket %s: %v", key, bucket, err)
	}
}

func put(t testing.TB, conn *nats.Conn, bucket, key string, value []byte) error {
	t.Helper()
	subject := "$KV." + bucket + "." + key
	last := uint64(0)
	switch newest, err := jetStream(t, conn).GetLastMsg("KV_"+bucket, subject); {
	case err == nil:
		last = newest.Sequence
	case !errors.Is(err, nats.ErrMsgNotFound):
		t.Fatalf("read %s: %v", subject, err)
	}
	_, err := jetStream(t, conn).PublishMsg(&nats.Msg{Subject: subject, Data: value, Header: nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(last, 10)}}})
	return err
}

// Drop leaves a delete marker under the key.
func Drop(t testing.TB, conn *nats.Conn, bucket, key string) {
	t.Helper()
	write(t, conn, &nats.Msg{Subject: "$KV." + bucket + "." + key, Header: nats.Header{"KV-Operation": []string{"DEL"}}})
}

func write(t testing.TB, conn *nats.Conn, record *nats.Msg) {
	t.Helper()
	if _, err := jetStream(t, conn).PublishMsg(record); err != nil {
		t.Fatalf("write %s: %v", record.Subject, err)
	}
}

func jetStream(t testing.TB, conn *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return js
}

// Serve writes the records of both groups into both of their stores, the first one first, each with a number
// above that of every record that it replaces. A role service that runs can copy the record into the second store
// before Serve does: Serve takes a copy that is there already only if it is the record that it was about to write.
func Serve(t testing.TB, conn *nats.Conn, small, rest roles.Group) {
	t.Helper()
	stores := []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket}
	for key, group := range map[string]roles.Group{bus.RoleGroupSmall: small, bus.RoleGroupRest: rest} {
		for _, bucket := range stores {
			if stored, err := jetStream(t, conn).GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key); err == nil {
				if before, err := roles.DecodeGroup(key, stored.Data); err == nil {
					group.Number = max(group.Number, before.Number)
				}
			} else if !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("read %s of bucket %s: %v", key, bucket, err)
			}
		}
		group.Number++
		PutGroup(t, conn, bus.RoleGroupsBucket, key, group)
		putCopy(t, conn, key, group)
	}
}

func putCopy(t testing.TB, conn *nats.Conn, key string, group roles.Group) {
	t.Helper()
	value, err := roles.EncodeGroup(key, group)
	if err != nil {
		t.Fatal(err)
	}
	refused := put(t, conn, bus.RoleGroupsCopyBucket, key, value)
	if refused == nil {
		return
	}
	there, err := jetStream(t, conn).GetLastMsg("KV_"+bus.RoleGroupsCopyBucket, "$KV."+bus.RoleGroupsCopyBucket+"."+key)
	if err != nil || !bytes.Equal(there.Data, value) {
		t.Fatalf("write %s of bucket %s: %v", key, bus.RoleGroupsCopyBucket, refused)
	}
}

// PutGroup writes the record of one group into one of its stores, as it is.
func PutGroup(t testing.TB, conn *nats.Conn, bucket, key string, group roles.Group) {
	t.Helper()
	value, err := roles.EncodeGroup(key, group)
	if err != nil {
		t.Fatal(err)
	}
	Put(t, conn, bucket, key, value)
}

// WriterBack writes that the read service has written the presences for this long without a break.
func WriterBack(t testing.TB, conn *nats.Conn, ago time.Duration) {
	t.Helper()
	value, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: time.Now().Add(-ago), Previous: time.Now().Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	Put(t, conn, native.PresenceBucket, native.ReadServiceKey, value)
}

// Private writes the whole list of the private projects with its marker, as Dispatch does: each value without
// a header, and a delete marker for a project that is public again.
func Private(t testing.TB, conn *nats.Conn, projects ...string) {
	t.Helper()
	prefix := "$KV." + bus.PrivateProjectsBucket + "."
	listed, err := jetStream(t, conn).StreamInfo(projectsStream, &nats.StreamInfoRequest{SubjectsFilter: prefix + ">"})
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range projects {
		write(t, conn, &nats.Msg{Subject: prefix + project, Data: []byte("private")})
	}
	for subject := range listed.State.Subjects {
		if key := strings.TrimPrefix(subject, prefix); key != bus.PrivateProjectsSyncedKey && !slices.Contains(projects, key) {
			Drop(t, conn, bus.PrivateProjectsBucket, key)
		}
	}
	write(t, conn, &nats.Msg{Subject: prefix + bus.PrivateProjectsSyncedKey, Data: Synced()})
}

// Synced is a value of the marker that Dispatch writes when the list is whole.
func Synced() []byte { return []byte(time.Now().UTC().Format(time.RFC3339Nano)) }
