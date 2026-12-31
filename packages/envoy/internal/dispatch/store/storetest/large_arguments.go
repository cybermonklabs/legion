//go:build testhooks

package storetest

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type LargeArguments struct {
	mu        sync.Mutex
	write     string
	largest   map[string]int
	uncounted []string
}

func NewLargeArguments() *LargeArguments {
	return &LargeArguments{largest: map[string]int{}}
}

func (r *LargeArguments) Begin(write string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.write = write
}

func (r *LargeArguments) Largest(write string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.largest[write]
}

func (r *LargeArguments) RequireLarge(t testing.TB, writes ...string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, write := range writes {
		if held := r.largest[write]; held <= store.LargeArgumentBytesForTest {
			t.Errorf("%s passed at most %d bytes of arguments to one statement, want more than %d: it shows nothing of a large write",
				write, held, store.LargeArgumentBytesForTest)
		}
	}
}

func (r *LargeArguments) RequireCounted(t testing.TB) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, statement := range r.uncounted {
		t.Errorf("a statement's arguments pass %d bytes in a kind the release does not count: %s",
			store.LargeArgumentBytesForTest, statement)
	}
}

func (r *LargeArguments) read(sql string, args []any) {
	held, counted := 0, 0
	var uncounted []string
	for index, arg := range args {
		bytes := heldBytes(reflect.ValueOf(arg), map[uintptr]struct{}{})
		counts := store.CountedArgumentBytesForTest(arg)
		held += bytes
		counted += counts
		if counts < bytes {
			uncounted = append(uncounted, fmt.Sprintf("argument %d, a %T holding %d bytes", index+1, arg, bytes))
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.largest[r.write] = max(r.largest[r.write], held)
	if held > store.LargeArgumentBytesForTest && counted <= store.LargeArgumentBytesForTest {
		r.uncounted = append(r.uncounted, fmt.Sprintf("%s ran %q with %s",
			r.write, statementStart(sql), strings.Join(uncounted, ", ")))
	}
}

func (r *LargeArguments) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.read(data.SQL, data.Args)
	return ctx
}

func (r *LargeArguments) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *LargeArguments) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			r.read(queued.SQL, queued.Arguments)
		}
	}
	return ctx
}

func (r *LargeArguments) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *LargeArguments) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func statementStart(sql string) string {
	start := strings.Join(strings.Fields(sql), " ")
	if len(start) > 120 {
		return start[:120] + "…"
	}
	return start
}

func heldBytes(value reflect.Value, seen map[uintptr]struct{}) int {
	switch value.Kind() {
	case reflect.String:
		return value.Len()
	case reflect.Pointer:
		if value.IsNil() {
			return 0
		}
		if _, read := seen[value.Pointer()]; read {
			return 0
		}
		seen[value.Pointer()] = struct{}{}
		return heldBytes(value.Elem(), seen)
	case reflect.Interface:
		if value.IsNil() {
			return 0
		}
		return heldBytes(value.Elem(), seen)
	case reflect.Slice, reflect.Array:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			return value.Len()
		}
		bytes := 0
		for index := range value.Len() {
			bytes += heldBytes(value.Index(index), seen)
		}
		return bytes
	case reflect.Map:
		bytes := 0
		for entry := value.MapRange(); entry.Next(); {
			bytes += heldBytes(entry.Key(), seen) + heldBytes(entry.Value(), seen)
		}
		return bytes
	case reflect.Struct:
		bytes := 0
		for index := range value.NumField() {
			bytes += heldBytes(value.Field(index), seen)
		}
		return bytes
	}
	return 0
}
