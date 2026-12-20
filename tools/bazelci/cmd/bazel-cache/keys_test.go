package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func runKeys(t *testing.T, log string) (int, map[string]string, string) {
	t.Helper()
	var out, errs bytes.Buffer
	status := execute(context.Background(), []string{"keys", log}, &out, &errs)
	keys := map[string]string{}
	if status == 0 {
		if err := json.Unmarshal(out.Bytes(), &keys); err != nil {
			t.Fatalf("bazel-cache keys printed no JSON object: %v\n%s", err, out.String())
		}
	}
	return status, keys, errs.String()
}

var hexKey = regexp.MustCompile(`^[0-9a-f]{64}(,[0-9a-f]{64})*$`)

// Each test target of a captured run has one input key; a run of the same inputs that the cache
// served has the same keys; a changed argument, environment, platform or source changes the key of
// the test it reaches.
func TestKeysAreEachTestsInputKey(t *testing.T) {
	variant := func(name string) map[string]string {
		status, keys, errs := runKeys(t, testdata("bazel", "variants", name, "execution-log.binpb.zst"))
		if status != 0 {
			t.Fatalf("keys of %s exited %d: %s", name, status, errs)
		}
		return keys
	}
	baseline := variant("baseline")
	if len(baseline) == 0 {
		t.Fatal("the baseline's log gave no key")
	}
	for label, key := range baseline {
		if !hexKey.MatchString(key) {
			t.Errorf("%s's key %q is no SHA-256 hex", label, key)
		}
	}
	if cached := variant("cached"); !equalKeys(cached, baseline) {
		t.Errorf("the cached run's keys %v differ from the baseline's %v", cached, baseline)
	}
	for _, name := range []string{"argument", "environment", "platform", "source-content"} {
		if changed := variant(name); equalKeys(changed, baseline) {
			t.Errorf("the %s variant's keys equal the baseline's: a key that does not change with its input", name)
		}
	}
}

// A sharded test's shards differ in their environment, so its key names each shard's.
func TestAShardedTestHasEachShardsKey(t *testing.T) {
	status, keys, errs := runKeys(t, testdata("bazel", "sharded", "execution-log.binpb.zst"))
	if status != 0 {
		t.Fatalf("keys exited %d: %s", status, errs)
	}
	sharded := false
	for _, key := range keys {
		sharded = sharded || strings.Contains(key, ",")
	}
	if !sharded {
		t.Fatalf("no key of the sharded run names more than one spawn: %v", keys)
	}
}

// A log holding an entry the reader does not know gives no key.
func TestKeysRefuseALogTheReaderDoesNotKnow(t *testing.T) {
	unknown := ranVariant(t, "baseline")
	editRanSpawns(t, unknown, func(fields [][]byte) [][]byte {
		return append(fields, ranBytesField(30, []byte("new field")))
	})
	if status, _, errs := runKeys(t, filepath.Join(unknown, "execution-log.binpb.zst")); status != 1 || !strings.Contains(errs, "Spawn field 30") {
		t.Fatalf("keys of an unknown log exited %d (%s), want 1 naming Spawn field 30", status, errs)
	}
}

func equalKeys(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for label, key := range a {
		if b[label] != key {
			return false
		}
	}
	return true
}
