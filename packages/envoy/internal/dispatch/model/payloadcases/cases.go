// Package payloadcases holds the payload a write stored to the recording of its event type
// (model/testdata/event_payloads), so a test of a writer finds a member that the write lost, added or
// changed.
package payloadcases

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type absent struct{}

// Absent is the value of a member that the recording holds and the write under test leaves out.
var Absent absent

// Require fails the test unless stored, one event's payload column, holds the members and the values
// of the recording at path. Each member of own, named by its dotted path in the recording, has the
// value given there in place of the recorded one.
func Require(t testing.TB, path string, stored []byte, own map[string]any) {
	t.Helper()
	want := read(t, path).Payload
	for name, value := range own {
		members, parents := want, strings.Split(name, ".")
		last := parents[len(parents)-1]
		for _, parent := range parents[:len(parents)-1] {
			members, _ = members[parent].(map[string]any)
		}
		if _, recorded := members[last]; !recorded {
			t.Fatalf("%s records no member %s", path, name)
		}
		if value == Absent {
			delete(members, last)
			continue
		}
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode the member %s: %v", name, err)
		}
		members[last] = decode[any](t, raw)
	}
	if got := decode[map[string]any](t, stored); !reflect.DeepEqual(got, want) {
		t.Errorf("the stored payload is\n%s\nwant the recording %s with this write's own values,\n%v\ngot\n%v", stored, path, want, got)
	}
}

// RequireNewest is Require of the newest event of the recording's type that db holds.
func RequireNewest(t testing.TB, db interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, path string, own map[string]any) {
	t.Helper()
	kind := read(t, path).Type
	var stored []byte
	if err := db.QueryRow(context.Background(), `select payload from events where type = $1 order by id desc limit 1`, kind).Scan(&stored); err != nil {
		t.Fatalf("read the newest %s: %v", kind, err)
	}
	Require(t, path, stored, own)
}

type recording struct {
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
}

func read(t testing.TB, path string) recording {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the recorded payload: %v", err)
	}
	return decode[recording](t, raw)
}

func decode[T any](t testing.TB, raw []byte) T {
	t.Helper()
	var value T
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return value
}
