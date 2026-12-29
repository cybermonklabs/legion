// Package rolestoretest makes the stores of the role service on real servers, and writes into them what
// other programs write there. Each connection that it takes may do everything.
package rolestoretest

import (
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const projectsStream = "KV_" + bus.PrivateProjectsBucket

// Buckets are the buckets that rolestore.Open wants. The stream of each has KV_ before its name.
func Buckets() []string {
	return []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleOutcomesBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket,
		native.PresenceBucket, native.MarksBucket, bus.PrivateProjectsBucket,
	}
}

// Configs are the streams of all stores, as the provisioning has to make them.
func Configs() map[string]nats.StreamConfig {
	configs := map[string]nats.StreamConfig{
		bus.Stream: {
			Subjects: []string{
				"notifications.agent.>", "notifications.legion.>", "notifications.envoy.notice.>",
				bus.KeptExpiredSubjectPrefix + ">", bus.KeptDaemonPrefix + ">", bus.PrivateLegionWakeSubjects(),
			},
			MaxAge: 72 * time.Hour, Duplicates: 72 * time.Hour,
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
		case native.MarksBucket:
			row, err := topology.SessionMarks(id.New())
			if err != nil {
				panic(err)
			}
			config = *row.Stream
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
	config.Metadata = maps.Clone(config.Metadata)
	if config.Metadata == nil {
		config.Metadata = map[string]string{}
	}
	config.Metadata[bus.StreamIDMetadataKey] = id.New()
	testnats.CreateStreamOn(t, conn, config)
	testnats.AwaitStreamCopies(t, jetStream(t, conn), config.Name, config.Replicas)
	awaitWriters(t, cluster, config)
}

func awaitWriters(t testing.TB, cluster *testnats.Cluster, config nats.StreamConfig) {
	t.Helper()
	for _, subject := range config.Subjects {
		cluster.AwaitInterest(t, subject)
	}
}

// Provision makes every store that rolestore.Open wants, and the stream of the notices. The groups have no
// record, the private projects no list, the presences no writer and the minute passes no note yet: Serve, Private,
// WriterBack and Passed write them.
func Provision(t testing.TB, cluster *testnats.Cluster, conn *nats.Conn) {
	t.Helper()
	for _, config := range Configs() {
		Make(t, cluster, conn, config)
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
	subject := "$KV." + bucket + "." + key
	last := uint64(0)
	switch newest, err := jetStream(t, conn).GetLastMsg("KV_"+bucket, subject); {
	case err == nil:
		last = newest.Sequence
	case !errors.Is(err, nats.ErrMsgNotFound):
		t.Fatalf("read %s: %v", subject, err)
	}
	write(t, conn, &nats.Msg{Subject: subject, Data: value, Header: nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(last, 10)}}})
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

// Serve writes the records of both groups into both of their stores, each with the next number.
func Serve(t testing.TB, conn *nats.Conn, small, rest roles.Group) {
	t.Helper()
	for key, group := range map[string]roles.Group{bus.RoleGroupSmall: small, bus.RoleGroupRest: rest} {
		for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
			last, err := jetStream(t, conn).GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key)
			if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatal(err)
			}
			if err == nil {
				if before, err := roles.DecodeGroup(key, last.Data); err == nil {
					group.Number = max(group.Number, before.Number+1)
				}
			}
		}
		value, err := roles.EncodeGroup(key, group)
		if err != nil {
			t.Fatal(err)
		}
		Put(t, conn, bus.RoleGroupsBucket, key, value)
		Put(t, conn, bus.RoleGroupsCopyBucket, key, value)
	}
}

// WriterBack writes that a writer of the presences has run for this long without a break: native.ReadServiceKey or
// native.ListenersKey, or both if it names none.
func WriterBack(t testing.TB, conn *nats.Conn, ago time.Duration, writers ...string) {
	t.Helper()
	value, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: time.Now().Add(-ago), Previous: time.Now().Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if len(writers) == 0 {
		writers = []string{native.ReadServiceKey, native.ListenersKey}
	}
	for _, key := range writers {
		Put(t, conn, native.PresenceBucket, key, value)
	}
}

// Passed notes the minute passes of the role service.
func Passed(t testing.TB, conn *nats.Conn, passes rolelease.Passes) {
	t.Helper()
	value, err := rolelease.EncodePasses(passes)
	if err != nil {
		t.Fatal(err)
	}
	Put(t, conn, bus.RoleSuccessionBucket, rolelease.PassesKey, value)
}

// Marks is the store of suspend marks as an owner writes it. conn keeps nothing for a new connection
// (nats.ReconnectBufSize(-1)).
type Marks struct {
	t     testing.TB
	store *markstore.Store
	conn  *nats.Conn
}

func MarksOver(t testing.TB, conn *nats.Conn) Marks {
	t.Helper()
	store, err := markstore.New(conn, "rolestoretest", nil)
	if err != nil {
		t.Fatal(err)
	}
	return Marks{t, store, conn}
}

// Suspend sets a mark that stands.
func (m Marks) Suspend(name rolelease.MarkName, id string, at time.Time) {
	m.t.Helper()
	m.write(name, func(ctx context.Context, found markstore.Reading) (uint64, error) {
		return m.store.Set(ctx, found, native.Mark{State: native.MarkStateStands, ID: id, At: at.UTC(), Host: "host", Title: "agent"})
	})
}

// End ends the mark that stands.
func (m Marks) End(name rolelease.MarkName, at time.Time) {
	m.t.Helper()
	m.write(name, func(ctx context.Context, found markstore.Reading) (uint64, error) {
		return m.store.End(ctx, found, native.MarkEndResumed, at.UTC())
	})
}

// Complete says that every mark of the owner is right in the present store.
func (m Marks) Complete(owner string) {
	m.t.Helper()
	m.write(rolelease.MarkName{Owner: owner}, m.store.SetComplete)
}

// Leave says too that the owner never comes back, as an operator does.
func (m Marks) Leave(owner string) {
	m.t.Helper()
	found, err := m.store.Read(testwait.Context(m.t), owner, "")
	if err != nil {
		m.t.Fatal(err)
	}
	value, err := native.EncodeComplete(native.Complete{Store: found.Store, IsOwnerGone: true})
	if err != nil {
		m.t.Fatal(err)
	}
	key, err := native.CompleteKey(owner)
	if err != nil {
		m.t.Fatal(err)
	}
	write(m.t, m.conn, &nats.Msg{Subject: "$KV." + native.MarksBucket + "." + key, Data: value})
}

func (m Marks) write(name rolelease.MarkName, write func(context.Context, markstore.Reading) (uint64, error)) {
	m.t.Helper()
	ctx := testwait.Context(m.t)
	found, err := m.store.Read(ctx, name.Owner, name.Session)
	if err == nil {
		_, err = write(ctx, found)
	}
	if err != nil {
		m.t.Fatal(err)
	}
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
	write(t, conn, &nats.Msg{Subject: prefix + bus.PrivateProjectsSyncedKey, Data: []byte(time.Now().UTC().Format(time.RFC3339Nano))})
}
