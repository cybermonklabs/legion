package storetest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

// Record is a value that a store takes for one of the service's own, since it has a version.
func Record(text string) []byte { return fmt.Appendf(nil, `{"v":1,"text":%q}`, text) }

const bucketKey = "ACME.reviewer"

func givenBack(t *testing.T, key, text string) []byte {
	t.Helper()
	role, err := rolelease.ParseRole(key)
	epoch := 1 + slices.Index([]string{"one", "two", "three", "four"}, text)
	if err != nil || epoch == 0 {
		t.Fatalf("the contract has no lease %q of %s (%v)", text, key, err)
	}
	raw, err := rolelease.EncodeLease(rolelease.Lease{Role: role, Epoch: uint64(epoch), ReleasedAt: time.UnixMilli(1)})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestBucket runs the cases of a bucket whose records are only written. open gives an empty one for each case.
// Each record is a lease that was given back long ago, since a store can refuse that any other one is gone.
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
		value = string(givenBack(c.t, key, want))
	}
	if err != nil || record.Found != (want != "") || string(record.Value) != value {
		c.t.Fatalf("Read(%s) = %+v (%v), want %q", key, record, err, value)
	}
	return record.Revision
}

func (c *bucketCase) write(key, value string, read uint64, want bool) {
	c.t.Helper()
	if landed, err := c.bucket.Write(c.ctx, key, givenBack(c.t, key, value), read); err != nil || landed != want {
		c.t.Fatalf("Write(%s, %q, %d) = %t (%v), want %t", key, value, read, landed, err, want)
	}
}

func (c *bucketCase) delete(key string, read uint64, want bool) {
	c.t.Helper()
	if landed, err := c.bucket.Delete(c.ctx, key, read); err != nil || landed != want {
		c.t.Fatalf("Delete(%s, %d) = %t (%v), want %t", key, read, landed, err, want)
	}
}
