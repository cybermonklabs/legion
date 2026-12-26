package topology_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type servedRequests struct {
	reconcile.Requester
	writes []string
}

func (r *servedRequests) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	if strings.HasPrefix(subject, "$JS.API.STREAM.CREATE.") || strings.HasPrefix(subject, "$JS.API.STREAM.UPDATE.") {
		r.writes = append(r.writes, subject)
	}
	return r.Requester.RequestWithContext(ctx, subject, body)
}

func TestServedStreamAtomicPublishLifecycle(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	fixture := createOnlyFixture{url: url}
	for _, createOnly := range []bool{false, true} {
		for _, atomic := range []bool{false, true} {
			t.Run(fmt.Sprintf("create-only=%t/atomic=%t", createOnly, atomic), func(t *testing.T) {
				conn, row := fixture.connect(t)
				row.Consumers = nil
				row.AllowAtomic = atomic
				requests := &servedRequests{Requester: conn}
				var changes []reconcile.Change
				var err error
				if createOnly {
					var differences []reconcile.Difference
					changes, differences, err = reconcile.CreateOnly(testwait.Context(t), requests, row)
					if len(differences) != 0 {
						t.Fatalf("CreateOnly returned differences %v", differences)
					}
				} else {
					changes, err = reconcile.Apply(testwait.Context(t), requests, []topology.Store{row}, reconcile.Options{})
				}
				if err != nil || !slices.Equal(changes, []reconcile.Change{{Stream: row.Name()}}) {
					t.Fatalf("create returned %v, %v; want the stream made", changes, err)
				}
				if !slices.Equal(requests.writes, []string{"$JS.API.STREAM.CREATE." + row.Name()}) {
					t.Fatalf("create sent %v, want one stream create", requests.writes)
				}
				admin, err := jetstream.New(conn, testnats.RequestTimeout(t))
				if err != nil {
					t.Fatal(err)
				}
				stream, err := admin.Stream(testwait.Context(t), row.Name())
				if err != nil {
					t.Fatal(err)
				}
				if got := stream.CachedInfo().Config.AllowAtomicPublish; got != atomic {
					t.Fatalf("created allow_atomic = %t, want %t", got, atomic)
				}
				if identity := stream.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]; identity != "" {
					t.Fatalf("ordinary stream acquired identity %q", identity)
				}
				requireServedUnchanged(t, requests, row)
			})
		}
	}
	for _, atomic := range []bool{false, true} {
		t.Run(fmt.Sprintf("update/atomic=%t", atomic), func(t *testing.T) {
			conn, row := fixture.connect(t)
			row.Consumers = nil
			row.AllowAtomic = atomic
			admin, err := jetstream.New(conn, testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			held := modernConfig[jetstream.StreamConfig](t, row.Name(), row.CreateConfig())
			held.AllowAtomicPublish = !atomic
			if _, err := admin.CreateStream(testwait.Context(t), held); err != nil {
				t.Fatal(err)
			}
			requests := &servedRequests{Requester: conn}
			differences, err := reconcile.Check(testwait.Context(t), requests, []topology.Store{row})
			declared, deployed := "absent", "true"
			if atomic {
				declared, deployed = "true", "absent"
			}
			want := []reconcile.Difference{{Stream: row.Name(), Field: "allow_atomic", Declared: declared, Deployed: deployed}}
			if err != nil || !slices.Equal(differences, want) {
				t.Fatalf("Check returned %v, %v; want %v", differences, err, want)
			}
			if len(requests.writes) != 0 {
				t.Fatalf("Check sent writes %v", requests.writes)
			}
			changes, err := reconcile.Apply(testwait.Context(t), requests, []topology.Store{row}, reconcile.Options{})
			wantChanges := []reconcile.Change{{Stream: row.Name(), Field: "allow_atomic", From: deployed, To: declared}}
			if err != nil || !slices.Equal(changes, wantChanges) {
				t.Fatalf("Apply returned %v, %v; want %v", changes, err, wantChanges)
			}
			if !slices.Equal(requests.writes, []string{"$JS.API.STREAM.UPDATE." + row.Name()}) {
				t.Fatalf("Apply sent %v, want one stream update", requests.writes)
			}
			stream, err := admin.Stream(testwait.Context(t), row.Name())
			if err != nil {
				t.Fatal(err)
			}
			if got := stream.CachedInfo().Config.AllowAtomicPublish; got != atomic {
				t.Fatalf("updated allow_atomic = %t, want %t", got, atomic)
			}
			requireServedUnchanged(t, requests, row)
		})
	}
}

func TestServedStreamRepublishLifecycle(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	fixture := createOnlyFixture{url: url}
	for _, drift := range []string{"none", "missing", "source", "destination", "headers-only", "undeclared"} {
		t.Run(drift, func(t *testing.T) {
			conn, row := fixture.connect(t)
			row.Consumers = nil
			row.Stream.RePublish = &nats.RePublish{Source: row.Stream.Subjects[0], Destination: "served-copy." + row.Name() + ".>"}
			requests := &servedRequests{Requester: conn}
			if _, err := reconcile.Apply(testwait.Context(t), requests, []topology.Store{row}, reconcile.Options{}); err != nil {
				t.Fatal(err)
			}
			requireServedUnchanged(t, requests, row)
			admin, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			info, err := admin.StreamInfo(row.Name(), testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(info.Config.RePublish, row.Stream.RePublish) {
				t.Fatalf("created republish = %+v, want %+v", info.Config.RePublish, row.Stream.RePublish)
			}
			switch drift {
			case "none":
				return
			case "missing":
				info.Config.RePublish = nil
			case "source":
				info.Config.RePublish.Source = strings.TrimSuffix(row.Stream.Subjects[0], ">") + "narrow.>"
			case "destination":
				info.Config.RePublish.Destination = "wrong-copy.>"
			case "headers-only":
				info.Config.RePublish.HeadersOnly = true
			case "undeclared":
				row.Stream.RePublish = nil
			}
			if drift != "undeclared" {
				if _, err := admin.UpdateStream(&info.Config, testnats.MaxWait(t)); err != nil {
					t.Fatal(err)
				}
			}
			requests.writes = nil
			differences, err := reconcile.Check(testwait.Context(t), requests, []topology.Store{row})
			if err != nil || len(differences) != 1 || differences[0].Field != "republish" || len(requests.writes) != 0 {
				t.Fatalf("Check returned %v, %v and writes %v; want one republish difference and no writes", differences, err, requests.writes)
			}
			changes, err := reconcile.Apply(testwait.Context(t), requests, []topology.Store{row}, reconcile.Options{})
			if err != nil || len(changes) != 1 || changes[0].Field != "republish" {
				t.Fatalf("Apply returned %v, %v; want one republish update", changes, err)
			}
			if !slices.Equal(requests.writes, []string{"$JS.API.STREAM.UPDATE." + row.Name()}) {
				t.Fatalf("Apply sent %v, want one stream update", requests.writes)
			}
			info, err = admin.StreamInfo(row.Name(), testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(info.Config.RePublish, row.Stream.RePublish) {
				t.Fatalf("updated republish = %+v, want %+v", info.Config.RePublish, row.Stream.RePublish)
			}
			requireServedUnchanged(t, requests, row)
		})
	}
}

func requireServedUnchanged(t *testing.T, requests *servedRequests, row topology.Store) {
	t.Helper()
	requests.writes = nil
	differences, err := reconcile.Check(testwait.Context(t), requests, []topology.Store{row})
	if err != nil || len(differences) != 0 {
		t.Fatalf("Check returned %v, %v; want no differences", differences, err)
	}
	changes, err := reconcile.Apply(testwait.Context(t), requests, []topology.Store{row}, reconcile.Options{})
	if err != nil || len(changes) != 0 || len(requests.writes) != 0 {
		t.Fatalf("second Apply returned %v, %v and sent %v; want no changes or writes", changes, err, requests.writes)
	}
	changes, differences, err = reconcile.CreateOnly(testwait.Context(t), requests, row)
	if err != nil || len(changes) != 0 || len(differences) != 0 || len(requests.writes) != 0 {
		t.Fatalf("second CreateOnly returned %v, %v, %v and sent %v; want no changes, differences or writes", changes, differences, err, requests.writes)
	}
}

func TestServedStreamAtomicUpdatePreservesUnknownKeys(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	fixture := createOnlyFixture{url: url}
	conn, row := fixture.connect(t)
	row.Consumers = nil
	if _, err := reconcile.Apply(testwait.Context(t), conn, []topology.Store{row}, reconcile.Options{}); err != nil {
		t.Fatal(err)
	}
	row.AllowAtomic = true
	requester := &unknownServedKey{Requester: conn}
	changes, err := reconcile.Apply(testwait.Context(t), requester, []topology.Store{row}, reconcile.Options{})
	var refusal *reconcile.Refusal
	if !errors.As(err, &refusal) || refusal.Field != "future_stream_setting" || len(changes) != 1 || changes[0].Field != "allow_atomic" {
		t.Fatalf("Apply returned %v, %v; want atomic update and unknown-key refusal", changes, err)
	}
	if string(requester.updated["future_stream_setting"]) != `{"keep":"verbatim"}` || string(requester.updated["allow_atomic"]) != "true" {
		t.Fatalf("update = %s; want unknown key preserved and allow_atomic true", mustServedJSON(t, requester.updated))
	}
	if !servedStreamConfig(t, newServedAdmin(t, conn), row.Name()).AllowAtomicPublish {
		t.Fatal("the atomic update did not reach the server")
	}
}

type unknownServedKey struct {
	reconcile.Requester
	updated map[string]json.RawMessage
}

func (r *unknownServedKey) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	if strings.HasPrefix(subject, "$JS.API.STREAM.UPDATE.") {
		if err := json.Unmarshal(body, &r.updated); err != nil {
			return nil, err
		}
		forwardedConfig := maps.Clone(r.updated)
		delete(forwardedConfig, "future_stream_setting")
		forwarded, err := json.Marshal(forwardedConfig)
		if err != nil {
			return nil, err
		}
		return r.Requester.RequestWithContext(ctx, subject, forwarded)
	}
	answer, err := r.Requester.RequestWithContext(ctx, subject, body)
	if err != nil || !strings.HasPrefix(subject, "$JS.API.STREAM.INFO.") {
		return answer, err
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(answer.Data, &decoded); err != nil {
		return nil, err
	}
	var config map[string]json.RawMessage
	if err := json.Unmarshal(decoded["config"], &config); err != nil {
		return nil, err
	}
	config["future_stream_setting"] = json.RawMessage(`{"keep":"verbatim"}`)
	decoded["config"], err = json.Marshal(config)
	if err != nil {
		return nil, err
	}
	answer.Data, err = json.Marshal(decoded)
	return answer, err
}

func mustServedJSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestServedStreamMessageTTLLifecycle(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	fixture := createOnlyFixture{url: url}
	for _, create := range []bool{false, true} {
		t.Run(fmt.Sprintf("create=%t", create), func(t *testing.T) {
			conn, row := fixture.connect(t)
			row.Consumers = nil
			row.Stream.AllowMsgTTL = true
			admin, err := jetstream.New(conn, testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			if !create {
				held := modernConfig[jetstream.StreamConfig](t, row.Name(), row.CreateConfig())
				held.AllowMsgTTL = false
				if _, err := admin.CreateStream(testwait.Context(t), held); err != nil {
					t.Fatal(err)
				}
			}
			requests := &servedRequests{Requester: conn}
			if !create {
				differences, err := reconcile.Check(testwait.Context(t), requests, []topology.Store{row})
				want := []reconcile.Difference{{Stream: row.Name(), Field: "allow_msg_ttl", Declared: "true", Deployed: "false"}}
				if err != nil || !slices.Equal(differences, want) || len(requests.writes) != 0 {
					t.Fatalf("Check returned %v, %v and writes %v; want %v and no writes", differences, err, requests.writes, want)
				}
			}
			changes, err := reconcile.Apply(testwait.Context(t), requests, []topology.Store{row}, reconcile.Options{})
			if err != nil || len(changes) != 1 {
				t.Fatalf("Apply returned %v, %v; want one change", changes, err)
			}
			if !create && changes[0] != (reconcile.Change{Stream: row.Name(), Field: "allow_msg_ttl", From: "false", To: "true"}) {
				t.Fatalf("Apply returned %v, want allow_msg_ttl enabled", changes)
			}
			requireServedUnchanged(t, requests, row)
			row.Stream.AllowMsgTTL = false
			differences, err := reconcile.Check(testwait.Context(t), requests, []topology.Store{row})
			want := []reconcile.Difference{{Stream: row.Name(), Field: "allow_msg_ttl", Declared: "false", Deployed: "true"}}
			if err != nil || !slices.Equal(differences, want) {
				t.Fatalf("Check returned %v, %v; want %v", differences, err, want)
			}
			changes, err = reconcile.Apply(testwait.Context(t), requests, []topology.Store{row}, reconcile.Options{})
			var refusal *reconcile.Refusal
			if !errors.As(err, &refusal) || refusal.Difference != want[0] || !strings.Contains(refusal.Reason, "message TTL status can not be disabled") || len(changes) != 0 || len(requests.writes) != 0 {
				t.Fatalf("Apply returned %v, %v and writes %v; want a TTL-disable refusal and no write", changes, err, requests.writes)
			}
			stream, err := admin.Stream(testwait.Context(t), row.Name())
			if err != nil {
				t.Fatal(err)
			}
			if !stream.CachedInfo().Config.AllowMsgTTL {
				t.Fatal("the refused update disabled message TTLs")
			}
		})
	}
}

func TestServedMailboxKeepsRepublishAndMessageTTLs(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	row := limitedIdentityStore(t, native.MailboxStream)
	requests := &servedRequests{Requester: conn}
	if changes, err := reconcile.Apply(testwait.Context(t), requests, []topology.Store{row}, reconcile.Options{Hold: true, BeforeCut: true}); err != nil || len(changes) != 1 {
		t.Fatalf("Apply returned %v, %v; want the mailbox stream made", changes, err)
	}
	requireServedUnchanged(t, requests, row)
	admin, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := admin.StreamInfo(row.Name(), testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Config.AllowMsgTTL || !reflect.DeepEqual(info.Config.RePublish, row.Stream.RePublish) {
		t.Fatalf("mailbox TTL %t, republish %+v; want TTL enabled and %+v", info.Config.AllowMsgTTL, info.Config.RePublish, row.Stream.RePublish)
	}
	live, err := conn.SubscribeSync("envoy.live.session.ses_topology.context")
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Publish("notifications.envoy.mailbox.session.ses_topology.context", []byte("mailbox copy"), nats.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	republished, err := live.NextMsgWithContext(testwait.Context(t))
	if err != nil || string(republished.Data) != "mailbox copy" {
		t.Fatalf("republished message = %v, %v; want mailbox copy", republished, err)
	}
}

func TestServedStreamIdentityBelongsToOneCreation(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	admin, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{native.MailboxStream, "KV_" + topology.RoleLeaseBucket, "KV_" + topology.RoleSuccessionBucket} {
		t.Run(name, func(t *testing.T) {
			row := limitedIdentityStore(t, name)
			requests := &servedRequests{Requester: conn}
			changes, differences, err := reconcile.CreateOnly(testwait.Context(t), requests, row)
			if err != nil || len(changes) != 1 || len(differences) != 0 {
				t.Fatalf("CreateOnly returned %v, %v, %v; want the stream made", changes, differences, err)
			}
			config := servedStreamConfig(t, admin, name)
			identity := config.Metadata[bus.StreamIDMetadataKey]
			if len(identity) != 32 || strings.Trim(identity, "0123456789abcdef") != "" {
				t.Fatalf("stream identity = %q, want 32 lowercase hex digits", identity)
			}
			if row.Config().Metadata[bus.StreamIDMetadataKey] != "" {
				t.Fatal("create changed the declaration's metadata")
			}
			requireServedUnchanged(t, requests, row)
			config.MaxBytes = 512 << 10
			config.Metadata["undeclared"] = "remove"
			if _, err := admin.UpdateStream(testwait.Context(t), config); err != nil {
				t.Fatal(err)
			}
			changes, err = reconcile.Apply(testwait.Context(t), requests, []topology.Store{row}, reconcile.Options{})
			want := []changeKey{{name, "", "max_bytes"}, {name, "", "metadata.undeclared"}}
			if err != nil || !slices.Equal(changeKeys(changes), want) {
				t.Fatalf("Apply returned %v, %v; want %v", changes, err, want)
			}
			config = servedStreamConfig(t, admin, name)
			if config.Metadata[bus.StreamIDMetadataKey] != identity || config.Metadata["undeclared"] != "" {
				t.Fatalf("updated metadata = %v, want identity %q retained and undeclared removed", config.Metadata, identity)
			}
			requireServedUnchanged(t, requests, row)
			if err := admin.DeleteStream(testwait.Context(t), name); err != nil {
				t.Fatal(err)
			}
			if _, _, err := reconcile.CreateOnly(testwait.Context(t), requests, row); err != nil {
				t.Fatal(err)
			}
			recreated := servedStreamConfig(t, admin, name).Metadata[bus.StreamIDMetadataKey]
			if len(recreated) != 32 || strings.Trim(recreated, "0123456789abcdef") != "" || recreated == identity {
				t.Fatalf("recreated identity = %q, want a fresh 32-digit identity, not %q", recreated, identity)
			}
			requireServedUnchanged(t, requests, row)
		})
	}
}

func TestServedStreamNeverInventsAnExistingIdentity(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	admin, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", native.MailboxStream, "KV_" + topology.RoleLeaseBucket, "KV_" + topology.RoleSuccessionBucket} {
		row := limitedIdentityStore(t, name)
		t.Run(row.Name(), func(t *testing.T) {
			config := modernConfig[jetstream.StreamConfig](t, row.Name(), row.CreateConfig())
			if _, err := admin.CreateStream(testwait.Context(t), config); err != nil {
				t.Fatal(err)
			}
			requests := &servedRequests{Requester: conn}
			requireServedUnchanged(t, requests, row)
			if row.Stream != nil {
				row.Stream.MaxBytes = 2 << 20
			} else {
				row.Bucket.MaxBytes = 2 << 20
			}
			if _, err := reconcile.Apply(testwait.Context(t), requests, []topology.Store{row}, reconcile.Options{}); err != nil {
				t.Fatal(err)
			}
			if identity := servedStreamConfig(t, admin, row.Name()).Metadata[bus.StreamIDMetadataKey]; identity != "" {
				t.Fatalf("existing stream acquired identity %q", identity)
			}
		})
	}
}

func limitedIdentityStore(t *testing.T, name string) topology.Store {
	t.Helper()
	if name == "" {
		row := createOnlyRow("UNIDENTIFIED_ORDINARY", "unidentified-ordinary.>")
		row.Consumers = nil
		return row
	}
	row := atFixtureMsgSize(rowNamed(t, name))
	if row.Stream != nil {
		row.Stream.Replicas, row.Stream.MaxBytes = 1, 1<<20
	} else {
		row.Bucket.Replicas, row.Bucket.MaxBytes = 1, 1<<20
	}
	return row
}

func servedStreamConfig(t *testing.T, admin jetstream.JetStream, name string) jetstream.StreamConfig {
	t.Helper()
	stream, err := admin.Stream(testwait.Context(t), name)
	if err != nil {
		t.Fatal(err)
	}
	return stream.CachedInfo().Config
}

func newServedAdmin(t *testing.T, conn *nats.Conn) jetstream.JetStream {
	t.Helper()
	admin, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	return admin
}

func TestUnresolvedRoleStoresRemainUnmade(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	admin := newServedAdmin(t, conn)
	for _, name := range []string{topology.MailboxStream, "KV_" + topology.RoleLeaseBucket, "KV_" + topology.RoleSuccessionBucket} {
		t.Run(name, func(t *testing.T) {
			row := rowNamed(t, name)
			requests := &servedRequests{Requester: conn}
			changes, err := reconcile.Apply(testwait.Context(t), requests, []topology.Store{row}, reconcile.Options{Hold: true, BeforeCut: true})
			if err != nil || len(changes) != 1 || changes[0].Owing != reconcile.OwedUnresolved || len(requests.writes) != 0 {
				t.Fatalf("Apply returned %v, %v and writes %v; want the unresolved store owed without a create", changes, err, requests.writes)
			}
			if _, err := admin.Stream(testwait.Context(t), name); !errors.Is(err, jetstream.ErrStreamNotFound) {
				t.Fatalf("stream %s after Apply: %v, want it absent", name, err)
			}
			differences, err := reconcile.Check(testwait.Context(t), requests, []topology.Store{row})
			if err != nil || len(differences) != 1 || differences[0].Owing != reconcile.OwedUnresolved || len(requests.writes) != 0 {
				t.Fatalf("Check returned %v, %v and writes %v; want the absent store owed without a write", differences, err, requests.writes)
			}
		})
	}
}
