package testnats

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
)

type subscriptionContextKey struct{}

// SubscriptionContextTag identifies one subscription's context across the child
// context.WithCancel wrapper nats.go registers in Conn.contextSubs.
type SubscriptionContextTag struct {
	token *byte
}

// TagSubscriptionContext derives a child of ctx carrying a unique tag for
// SubscriptionContextOwners.
func TagSubscriptionContext(ctx context.Context) (context.Context, SubscriptionContextTag) {
	tag := SubscriptionContextTag{token: new(byte)}
	return context.WithValue(ctx, subscriptionContextKey{}, tag.token), tag
}

// nats.go owns JetStream subscription context cleanup through a connection-scoped linked
// list instead of per-watch goroutines, and exports no reader for that ownership list.
func SubscriptionContextOwners(t testing.TB, conn *natsgo.Conn, tag SubscriptionContextTag) int {
	t.Helper()
	count, err := subscriptionContextOwners(conn, tag)
	if err != nil {
		t.Fatalf("testnats: read subscription context owners: %v", err)
	}
	return count
}

func subscriptionContextOwners(conn *natsgo.Conn, tag SubscriptionContextTag) (int, error) {
	if conn == nil {
		return 0, errors.New("nil *nats.Conn")
	}
	if tag.token == nil {
		return 0, errors.New("zero SubscriptionContextTag")
	}
	value := reflect.ValueOf(conn).Elem()
	connType := value.Type()
	mutexStructField, ok := connType.FieldByName("contextMu")
	if !ok || mutexStructField.Type != reflect.TypeFor[sync.Mutex]() {
		return 0, errors.New("nats.Conn holds no contextMu sync.Mutex")
	}
	headStructField, ok := connType.FieldByName("contextSubs")
	if !ok || headStructField.Type.Kind() != reflect.Pointer || headStructField.Type.Elem().Kind() != reflect.Struct {
		return 0, errors.New("nats.Conn holds no contextSubs struct pointer")
	}
	ownerType := headStructField.Type.Elem()
	ctxField, ok := ownerType.FieldByName("ctx")
	if !ok || ctxField.Type != reflect.TypeFor[context.Context]() {
		return 0, errors.New("subscriptionContextOwner holds no ctx context.Context")
	}
	nextField, ok := ownerType.FieldByName("next")
	if !ok || nextField.Type != headStructField.Type {
		return 0, errors.New("subscriptionContextOwner holds no next pointer of the same type")
	}

	mutexField := value.FieldByIndex(mutexStructField.Index)
	lock := (*sync.Mutex)(unsafe.Pointer(mutexField.UnsafeAddr()))
	lock.Lock()
	var contexts []context.Context
	for node := value.FieldByIndex(headStructField.Index); !node.IsNil(); node = node.Elem().FieldByIndex(nextField.Index) {
		field := node.Elem().FieldByIndex(ctxField.Index)
		ownerCtx, _ := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(context.Context)
		contexts = append(contexts, ownerCtx)
	}
	lock.Unlock()

	count := 0
	for _, ownerCtx := range contexts {
		if ownerCtx != nil && ownerCtx.Value(subscriptionContextKey{}) == tag.token {
			count++
		}
	}
	return count, nil
}
