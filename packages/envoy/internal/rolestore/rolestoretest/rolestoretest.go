// Package rolestoretest makes the stores of the role service on real servers, and writes into them what
// other programs write there. Each connection that it takes may do everything.
package rolestoretest

import (
	"slices"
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
)

const (
	// MarkOwner is the owner of every mark that Mark writes, and MarkLane is where it reads.
	MarkOwner = "owner-1"
	MarkLane  = native.OwnerWakePrefix + MarkOwner

	marksStream    = "KV_" + native.MarksBucket
	projectsStream = "KV_" + bus.PrivateProjectsBucket
	otherStream    = "source-1"
)

// Buckets are the buckets that rolestore.Open wants, and fan-out's own, of which the service reads one
// key. The stream of each has KV_ before its name.
func Buckets() []string {
	return []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, rolestore.OutcomesBucket, bus.RoleClaimBucket,
		native.PresenceBucket, native.MarksBucket, native.FanoutBucket, bus.PrivateProjectsBucket,
	}
}

// Configs are the streams of all stores, as the provisioning has to make them.
func Configs() map[string]nats.StreamConfig {
	configs := map[string]nats.StreamConfig{
		rolestore.MailStream: {Subjects: []string{"notifications.envoy.mailbox.role.>"}, MaxMsgsPerSubject: 1, Discard: nats.DiscardNew, AllowDirect: true},
		bus.Stream: {
			Subjects: []string{
				"notifications.agent.>", "notifications.legion.>", "notifications.envoy.notice.>",
				bus.KeptExpiredSubjectPrefix + ">", bus.KeptDaemonPrefix + ">", native.OwnerWakePrefix + ">", bus.PrivateLegionWakeSubjects(),
			},
			MaxAge: 72 * time.Hour, Duplicates: 72 * time.Hour,
		},
	}
	for _, bucket := range Buckets() {
		config := nats.StreamConfig{
			Subjects: []string{"$KV." + bucket + ".>"}, MaxMsgsPerSubject: 1, Discard: nats.DiscardNew, AllowDirect: true, AllowRollup: true,
		}
		if bucket == rolestore.OutcomesBucket {
			config.MaxAge = rolelease.CopyAge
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
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	testnats.CreateStreamOn(t, conn, config)
	testnats.AwaitStreamCopies(t, jetStream(t, conn), config.Name, config.Replicas)
}

// Provision makes every store that rolestore.Open wants, and the stream of the notices. No suspend mark is
// missing in them. The groups have no record and the private projects no list yet: Serve and Private write
// them.
func Provision(t testing.TB, cluster *testnats.Cluster, conn *nats.Conn) {
	t.Helper()
	for _, config := range Configs() {
		Make(t, cluster, conn, config)
	}
	Reconcile(t, conn, MarksID(t, conn), 0)
}

// Lose deletes a stream and makes it again, empty. After a loss of the marks or of fan-out's own bucket a
// mark can be missing until Reconcile.
func Lose(t testing.TB, cluster *testnats.Cluster, conn *nats.Conn, stream string) {
	t.Helper()
	Delete(t, conn, stream)
	Make(t, cluster, conn, Configs()[stream])
}

// SetBack puts an old copy in the place of a stream, with an identity of its own, as a restore does.
func SetBack(t testing.TB, cluster *testnats.Cluster, conn *nats.Conn, stream string, old testnats.StreamSnapshot) {
	t.Helper()
	Delete(t, conn, stream)
	if err := testnats.RestoreStream(testwait.Context(t), conn, stream, old); err != nil {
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
}

// Delete deletes a stream.
func Delete(t testing.TB, conn *nats.Conn, stream string) {
	t.Helper()
	if err := jetStream(t, conn).DeleteStream(stream); err != nil {
		t.Fatalf("delete stream %s: %v", stream, err)
	}
}

// Put writes a record as it is.
func Put(t testing.TB, conn *nats.Conn, bucket, key string, value []byte) {
	t.Helper()
	write(t, conn, &nats.Msg{Subject: "$KV." + bucket + "." + key, Data: value})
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

// Serve writes the records of both groups.
func Serve(t testing.TB, conn *nats.Conn, small, rest roles.Group) {
	t.Helper()
	for key, group := range map[string]roles.Group{bus.RoleGroupSmall: small, bus.RoleGroupRest: rest} {
		value, err := roles.EncodeGroup(key, group)
		if err != nil {
			t.Fatal(err)
		}
		Put(t, conn, bus.RoleClaimBucket, key, value)
	}
}

// MarksID is the identity of the store of the suspend marks as it is now.
func MarksID(t testing.TB, conn *nats.Conn) string {
	t.Helper()
	info, err := jetStream(t, conn).StreamInfo(marksStream)
	if err != nil {
		t.Fatal(err)
	}
	return info.Config.Metadata[bus.StreamIDMetadataKey]
}

// Reconcile writes fan-out's word that no mark of the store with this identity is missing, in the
// generation that it reconciled. The first generation is 0.
func Reconcile(t testing.TB, conn *nats.Conn, marksID string, generation uint64) {
	t.Helper()
	value, err := native.EncodeMarksReconciled(native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: "fanout-1", Generation: generation})
	if err != nil {
		t.Fatal(err)
	}
	Put(t, conn, native.FanoutBucket, native.MarksReconciledKey, value)
}

// Mark suspends a session with mark n of this actor and binding generation. Projects are those that the
// mark sees, nil if nobody knows them.
func Mark(t testing.TB, conn *nats.Conn, session, actor string, binding, n uint64, projects []string) {
	t.Helper()
	record := native.MarkRecord{
		Owner: MarkOwner, Actor: actor, BindingGeneration: binding, N: n, PublicationID: "0123456789abcdef0123456789abcdef",
		Lane: MarkLane, Source: native.MarkPosition{StreamID: otherStream, Seq: 1}, MarkedAt: time.Now().UTC(), Version: 1,
		Term: native.MarkTerm{Counter: 1, StreamID: "fanout-1"},
	}
	if projects != nil {
		record.StoredVisibility = &native.Visibility{Known: true, Projects: slices.Sorted(slices.Values(projects))}
	}
	putMark(t, conn, session, record)
}

// Resume ends the mark of a session at this time.
func Resume(t testing.TB, conn *nats.Conn, session string, at time.Time) {
	t.Helper()
	stored, err := jetStream(t, conn).GetLastMsg(marksStream, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+session)
	if err != nil {
		t.Fatalf("read the mark of %s: %v", session, err)
	}
	record, err := native.DecodeMarkRecord(stored.Data)
	if err != nil {
		t.Fatal(err)
	}
	position := native.MarkPosition{StreamID: otherStream, Seq: 2}
	record.Version++
	record.Ended = &native.MarkEnded{Case: native.MarkEndCaseA, N: record.N, Applied: position, At: at.UTC(), Snapshot: position}
	putMark(t, conn, session, record)
}

func putMark(t testing.TB, conn *nats.Conn, session string, record native.MarkRecord) {
	t.Helper()
	value, err := native.EncodeMarkRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	Put(t, conn, native.MarksBucket, native.MarkRecordKeyPrefix+session, value)
}

// Private writes the whole list of the private projects with its marker, as Dispatch does: a project that
// is public again leaves a delete marker.
func Private(t testing.TB, conn *nats.Conn, projects ...string) {
	t.Helper()
	prefix := "$KV." + bus.PrivateProjectsBucket + "."
	listed, err := jetStream(t, conn).StreamInfo(projectsStream, &nats.StreamInfoRequest{SubjectsFilter: prefix + ">"})
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range projects {
		Put(t, conn, bus.PrivateProjectsBucket, project, []byte("private"))
	}
	for subject := range listed.State.Subjects {
		if key := strings.TrimPrefix(subject, prefix); key != bus.PrivateProjectsSyncedKey && !slices.Contains(projects, key) {
			Drop(t, conn, bus.PrivateProjectsBucket, key)
		}
	}
	Put(t, conn, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano)))
}
