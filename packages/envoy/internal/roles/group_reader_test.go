package roles

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAListenersReaderOutlivesAStoreAndAConnection(t *testing.T) {
	_, url := testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	made := func(bucket string) {
		t.Helper()
		if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, History: 64}); err != nil {
			t.Fatal(err)
		}
	}
	puts := func(bucket string, g Group) {
		t.Helper()
		kv, err := js.KeyValue(bucket)
		if err != nil {
			t.Fatal(err)
		}
		text, err := EncodeGroup(bus.RoleGroupRest, g)
		if err != nil {
			t.Fatal(err)
		}
		var last uint64
		if before, err := kv.Get(bus.RoleGroupRest); err == nil {
			last = before.Revision()
		}
		if _, err := kv.Update(bus.RoleGroupRest, text, last); err != nil {
			t.Fatal(err)
		}
	}
	deletes := func(bucket string) {
		t.Helper()
		if err := js.DeleteKeyValue(bucket); err != nil {
			t.Fatal(err)
		}
	}
	conn := testnats.Connect(t, url)
	reader := NewGroupReader(func(ctx context.Context, bucket string) (bus.KeyValue, error) {
		own, err := conn.JetStream()
		if err != nil {
			return bus.KeyValue{}, err
		}
		return bus.OpenKeyValue(ctx, conn, own, bucket)
	})
	says := func(when string, want Group, refused error) {
		t.Helper()
		before := time.Now()
		got, err := reader.ReadGroup(testwait.Context(t), bus.RoleGroupRest)
		if !errors.Is(err, refused) || !got.equal(want) || got.AskedAt.Before(before) || got.AskedAt.After(time.Now()) {
			t.Errorf("%s the reader says %s, asked at %s, %v, want %s, %v", when, shown(got.Group), got.AskedAt, err, shown(want), refused)
		}
	}
	moving := Group{Side: GroupMoving}
	listener, service := Group{Side: GroupListener, Number: 4}, Group{Side: GroupService, Number: 5}

	says("before the stores are made", moving, ErrNoGroup)
	made(bus.RoleGroupsBucket)
	puts(bus.RoleGroupsBucket, listener)
	says("with one of the two stores", listener, nil)
	made(bus.RoleGroupsCopyBucket)
	puts(bus.RoleGroupsCopyBucket, service)
	says("once the other store has a later record", service, nil)
	deletes(bus.RoleGroupsCopyBucket)
	says("after the loss of the later record", moving, ErrOlderGroup)

	conn.Close()
	if got, err := reader.ReadGroup(testwait.Context(t), bus.RoleGroupRest); err == nil || errors.Is(err, ErrNoGroup) || got.Side != GroupMoving {
		t.Errorf("on a closed connection the reader says %s, %v", shown(got.Group), err)
	}
	conn = testnats.Connect(t, url)
	says("on a new connection the memory stays", moving, ErrOlderGroup)
	puts(bus.RoleGroupsBucket, service)
	says("once the store that is left has the later record", service, nil)
}
