package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/roleservice"
)

// TestBucket runs the cases of a bucket. open gives an empty one for each case.
func TestBucket(t *testing.T, open func(t *testing.T) roleservice.Bucket) {
	const key = "ACME.reviewer"
	for name, run := range map[string]func(*bucketCase){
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
		"a deleted record is gone, and its key can be written again": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			c.delete(key, c.reads(key, "one"), true)
			gone := c.reads(key, "")
			c.write(key, "two", gone, true)
			c.reads(key, "two")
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
		"two keys do not touch each other": func(c *bucketCase) {
			c.write(key, "one", 0, true)
			c.write("reviewer", "two", 0, true)
			c.reads(key, "one")
			c.reads("reviewer", "two")
		},
		"an empty record is a record": func(c *bucketCase) {
			c.write(key, "", 0, true)
			if record, err := c.bucket.Read(c.ctx, key); err != nil || !record.Found || len(record.Value) != 0 {
				c.t.Errorf("the empty record is read as %+v (%v)", record, err)
			}
		},
	} {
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

// reads wants a record with this text, or none for an empty one, and returns its revision.
func (c *bucketCase) reads(key, want string) uint64 {
	c.t.Helper()
	record, err := c.bucket.Read(c.ctx, key)
	if err != nil || record.Found != (want != "") || string(record.Value) != want {
		c.t.Fatalf("Read(%s) = %+v (%v), want %q", key, record, err, want)
	}
	return record.Revision
}

func (c *bucketCase) write(key, value string, read uint64, want bool) {
	c.t.Helper()
	if landed, err := c.bucket.Write(c.ctx, key, []byte(value), read); err != nil || landed != want {
		c.t.Fatalf("Write(%s, %q, %d) = %t (%v), want %t", key, value, read, landed, err, want)
	}
}

func (c *bucketCase) delete(key string, read uint64, want bool) {
	c.t.Helper()
	if landed, err := c.bucket.Delete(c.ctx, key, read); err != nil || landed != want {
		c.t.Fatalf("Delete(%s, %d) = %t (%v), want %t", key, read, landed, err, want)
	}
}
