package storetest

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Record is a value that a store takes for one of the service's own, since it has a version.
func Record(text string) []byte { return fmt.Appendf(nil, `{"v":1,"text":%q}`, text) }

const bucketKey = "ACME.reviewer"

// TestBucket runs the cases of a bucket whose records are only written. open gives an empty one for each case.
func TestBucket(t *testing.T, open func(t *testing.T) roleservice.Bucket) {
	const key = bucketKey
	runBucket(t, open, map[string]func(*bucketCase){
		"a key that was never written has no record": func(c *bucketCase) {
			c.reads(key, "")
		},
		"a record is read back with the revision that replaces it": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			first := c.reads(key, "one")
			c.write(key, "two", first, true)
			if second := c.reads(key, "two"); second == first {
				c.t.Errorf("both records have revision %d", first)
			}
		},
		"a write under an old revision changes nothing": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			old := c.reads(key, "one")
			c.write(key, "two", old, true)
			c.write(key, "three", old, false)
			c.reads(key, "two")
		},
		"a write that expects no record changes none that is there": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			c.write(key, "two", 0, false)
			c.reads(key, "one")
		},
		"two keys do not touch each other": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			c.write("reviewer", "two", 0, true)
			c.reads(key, "one")
			c.reads("reviewer", "two")
		},
		"a filter lists the keys that it matches": func(c *bucketCase) {
			for _, key := range []string{"pair.a.b", "pair.a.c", "pair.d.b", "pair.d.b.x", "pairs.a.b"} {
				c.write(key, "one", 0, true)
			}
			for filter, want := range map[string][]string{
				"pair.a.*": {"pair.a.b", "pair.a.c"},
				"pair.>":   {"pair.a.b", "pair.a.c", "pair.d.b", "pair.d.b.x"},
			} {
				keys, err := c.bucket.Keys(c.ctx, filter)
				slices.Sort(keys)
				if err != nil || !slices.Equal(keys, want) {
					c.t.Errorf("%s lists %q (%v), want %q", filter, keys, err, want)
				}
			}
		},
	})
}

// TestDeletes runs the cases of a bucket whose records are deleted too.
func TestDeletes(t *testing.T, open func(t *testing.T) roleservice.Bucket) {
	const key = bucketKey
	runBucket(t, open, map[string]func(*bucketCase){
		"a deleted record is gone, and its key can be written again": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			c.delete(key, c.reads(key, "one"), true)
			c.reads(key, "")
			c.write(key, "two", 0, true)
			c.reads(key, "two")
		},
		"of two deletes one deletes": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			record := c.reads(key, "one")
			c.delete(key, record, true)
			c.delete(key, record, false)
			c.reads(key, "")
		},
		"a delete under an old revision deletes nothing": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			old := c.reads(key, "one")
			c.write(key, "two", old, true)
			c.delete(key, old, false)
			c.reads(key, "two")
		},
		"a write from before a delete does not bring the record back": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			old := c.reads(key, "one")
			c.delete(key, old, true)
			c.write(key, "two", old, false)
			c.reads(key, "")
		},
		"a delete that expects no record deletes none that is there": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			c.delete(key, 0, false)
			c.reads(key, "one")
		},
		"a deleted record leaves nothing behind": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			c.write(key, "two", c.reads(key, "one"), true)
			c.write(key, "three", c.reads(key, "two"), true)
			record := c.reads(key, "three")
			c.delete(key, record, true)
			if revision := c.reads(key, ""); revision != 0 {
				c.t.Errorf("then the key has revision %d", revision)
			}
			if keys, err := c.bucket.Keys(c.ctx, ">"); err != nil || len(keys) > 0 {
				c.t.Fatalf("then the bucket lists %q (%v), want none", keys, err)
			}
			c.write(key, "four", record, false)
			c.write(key, "four", record+1, false)
			c.write(key, "four", 0, true)
			c.reads(key, "four")
		},
	})
}

// TestIdentity runs the case of the links' own name. open opens the store again, and lose makes it anew, empty.
func TestIdentity(t *testing.T, open func(t *testing.T) roleservice.LinkStore, lose func(t *testing.T)) {
	t.Helper()
	identity := func() string {
		t.Helper()
		name, err := open(t).Identity(testwait.Context(t))
		if err != nil || name == "" {
			t.Fatalf("the identity is %q (%v)", name, err)
		}
		return name
	}
	before := identity()
	if landed, err := open(t).Write(testwait.Context(t), "one", []byte("{}"), 0); !landed || err != nil {
		t.Fatalf("a write lands: %v, %v", landed, err)
	}
	if again := identity(); again != before {
		t.Errorf("one store has the identities %s and %s", before, again)
	}
	lose(t)
	if after := identity(); after == before {
		t.Errorf("a store that was made again has the identity %s of the lost one", after)
	}
}

func runBucket(t *testing.T, open func(t *testing.T) roleservice.Bucket, cases map[string]func(*bucketCase)) {
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			run(&bucketCase{t: t, ctx: t.Context(), bucket: open(t)})
		})
	}
}

type bucketCase struct {
	t      *testing.T
	ctx    context.Context
	bucket roleservice.Bucket
}

func (c *bucketCase) reads(key, want string) uint64 {
	c.t.Helper()
	record, err := c.bucket.Read(c.ctx, key)
	value := ""
	if want != "" {
		value = string(Record(want))
	}
	if err != nil || record.Found != (want != "") || string(record.Value) != value {
		c.t.Fatalf("Read(%s) = %+v (%v), want %q", key, record, err, value)
	}
	return record.Revision
}

func (c *bucketCase) write(key, value string, read uint64, want bool) {
	c.t.Helper()
	if landed, err := c.bucket.Write(c.ctx, key, Record(value), read); err != nil || landed != want {
		c.t.Fatalf("Write(%s, %q, %d) = %t (%v), want %t", key, value, read, landed, err, want)
	}
}

func (c *bucketCase) delete(key string, read uint64, want bool) {
	c.t.Helper()
	if landed, err := c.bucket.Delete(c.ctx, key, read); err != nil || landed != want {
		c.t.Fatalf("Delete(%s, %d) = %t (%v), want %t", key, read, landed, err, want)
	}
}
