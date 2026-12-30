package jsstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/rolelease"
)

// Bucket binds rolelease storage to one physical connection. Only the lease bucket uses direct
// reads; the storage grant opens multi_last on that stream alone.
type Bucket struct {
	connection *connection
	bucket     string
	stream     string
	prefix     string
	directGets bool
}

// NewBucket binds an existing bucket for the life of attempt. conn must use NoReconnect and
// ReconnectBufSize(-1). It neither creates storage nor replaces the supplied connection.
func NewBucket(attempt context.Context, conn *nats.Conn, bucket string) (*Bucket, error) {
	captured, err := capture(attempt, conn)
	if err != nil {
		return nil, err
	}
	if err := literal(bucket); err != nil || strings.Contains(bucket, ".") {
		return nil, fmt.Errorf("jsstore: %q is no bucket name", bucket)
	}
	return &Bucket{connection: captured, bucket: bucket, stream: "KV_" + bucket, prefix: "$KV." + bucket + ".", directGets: bucket == rolelease.LeaseBucket}, nil
}

func (b *Bucket) subject(key string) string { return b.prefix + key }

func (b *Bucket) begin(ctx context.Context) (context.Context, func(), error) {
	return b.connection.begin(ctx)
}

// Get includes delete markers and the direct reply's Nats-UpTo-Sequence. A 404 from either read
// path proves no absence: the caller confirms it with Absent before using it.
func (b *Bucket) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	if !b.directGets {
		return b.GetFromLeader(ctx, key)
	}
	if err := literal(key); err != nil {
		return rolelease.Entry{}, err
	}
	ctx, done, err := b.begin(ctx)
	if err != nil {
		return rolelease.Entry{}, err
	}
	defer done()
	page, err := b.direct(ctx, []string{key})
	if err != nil {
		return rolelease.Entry{}, err
	}
	entry, held := page.entries[key]
	if !held {
		return rolelease.Entry{}, fmt.Errorf("jsstore: the direct get of %s omitted its requested key", key)
	}
	return entry, nil
}

func (b *Bucket) entryOfMessage(key string, msg storedMessage, upTo uint64) (rolelease.Entry, error) {
	if msg.Subject != b.subject(key) {
		return rolelease.Entry{}, fmt.Errorf("jsstore: the leader answered %q for key %s", msg.Subject, key)
	}
	headers, err := decodeHeaders(msg.Header)
	if err != nil {
		return rolelease.Entry{}, err
	}
	deleted, err := markerOf(header(headers, "KV-Operation"))
	if err != nil {
		return rolelease.Entry{}, err
	}
	return rolelease.Entry{Key: key, Value: msg.Data, Revision: msg.Sequence, Deleted: deleted, UpTo: upTo}, nil
}

// Absent uses the leader's subject index, retrying a listed but missing message once through a
// second index read. A still-listed unreadable subject is ErrUnreadableSubject.
func (b *Bucket) Absent(ctx context.Context, key string) (bool, error) {
	if err := literal(key); err != nil {
		return false, err
	}
	ctx, done, err := b.begin(ctx)
	if err != nil {
		return false, err
	}
	defer done()
	read, _, err := b.connection.readSubject(ctx, b.stream, b.subject(key), 0)
	if err != nil {
		return false, err
	}
	return !read.Listed || read.Marker, nil
}

// Leader returns the stream's leader-tested tail together with stamp's confirmed absence.
// An unclustered server's STREAM.INFO names itself as leader and is valid.
func (b *Bucket) Leader(ctx context.Context) (rolelease.LeaderRead, error) {
	ctx, done, err := b.begin(ctx)
	if err != nil {
		return rolelease.LeaderRead{}, err
	}
	defer done()
	read, last, err := b.connection.readSubject(ctx, b.stream, b.subject(rolelease.StampKey), 0)
	if err != nil {
		return rolelease.LeaderRead{}, err
	}
	return rolelease.LeaderRead{LastSequence: last, StampAbsent: !read.Listed || read.Marker}, nil
}

// List accepts only stable leader pages and closing reads. Each lease value page is read through
// multi_last with stamp and accepted only at or above that listing's stream sequence.
// A value newer than the listing's sequence restarts the listing rather than mixing two states.
// The listing names filters as asked, none for every key. Its LastSequence is also its Tail: the
// last sequence that the stream's leader answered after the call began. It uses no consumer, so
// filters may overlap, and a key that two of them match is listed once.
func (b *Bucket) List(ctx context.Context, filters ...string) (rolelease.Listing, error) {
	asked := slices.Clone(filters)
	for _, filter := range filters {
		if err := bus.CheckFilterSubject(filter); err != nil {
			return rolelease.Listing{}, err
		}
	}
	ctx, done, err := b.begin(ctx)
	if err != nil {
		return rolelease.Listing{}, err
	}
	defer done()
	if len(filters) == 0 {
		filters = []string{">"}
	}
	for {
		keys, fence, stable, err := b.listKeys(ctx, filters)
		if err != nil {
			return rolelease.Listing{}, err
		}
		if !stable {
			if err := ctx.Err(); err != nil {
				return rolelease.Listing{}, err
			}
			continue
		}
		listing := rolelease.Listing{Filters: asked, LastSequence: fence, Tail: fence}
		if err := b.readListed(ctx, keys, fence, &listing); err != nil {
			return rolelease.Listing{}, err
		}
		if slices.ContainsFunc(listing.Entries, func(entry rolelease.Entry) bool { return entry.Revision > fence }) {
			if err := ctx.Err(); err != nil {
				return rolelease.Listing{}, err
			}
			continue
		}
		slices.SortFunc(listing.Entries, func(x, y rolelease.Entry) int { return cmp.Compare(x.Revision, y.Revision) })
		return listing, nil
	}
}

func (b *Bucket) listKeys(ctx context.Context, filters []string) ([]string, uint64, bool, error) {
	keys := make(map[string]struct{})
	totals := make([]int, len(filters))
	var fence uint64
	var created time.Time
	first := true
	for i, filter := range filters {
		for offset := 0; ; {
			page, err := b.connection.info(ctx, b.stream, b.subject(filter), offset)
			if err != nil {
				return nil, 0, false, err
			}
			if first {
				fence, created, first = page.State.LastSeq, page.Created, false
			}
			if offset == 0 {
				totals[i] = page.Total
			}
			if page.State.LastSeq != fence || !page.Created.Equal(created) || page.Total != totals[i] {
				return nil, 0, false, nil
			}
			if page.Total < 0 || (page.Total > 0 && page.Offset != offset) || len(page.State.Subjects) > page.Total-offset {
				return nil, 0, false, errors.New("jsstore: incomplete or inconsistent subject page")
			}
			for subject, count := range page.State.Subjects {
				key, ok := strings.CutPrefix(subject, b.prefix)
				if !ok || count == 0 || !bus.SubjectContains(b.subject(filter), subject) {
					return nil, 0, false, fmt.Errorf("jsstore: unexpected subject %s in the leader's listing", subject)
				}
				keys[key] = struct{}{}
			}
			offset += len(page.State.Subjects)
			if offset == page.Total {
				break
			}
			if len(page.State.Subjects) == 0 {
				return nil, 0, false, fmt.Errorf("jsstore: subject page stopped at %d of %d", offset, page.Total)
			}
		}
	}
	for i, filter := range filters {
		closing, err := b.connection.info(ctx, b.stream, b.subject(filter), totals[i])
		if err != nil {
			return nil, 0, false, err
		}
		if closing.State.LastSeq != fence || !closing.Created.Equal(created) || closing.Total != totals[i] {
			return nil, 0, false, nil
		}
	}
	return slices.Sorted(maps.Keys(keys)), fence, true, nil
}

func stampKeys(keys []string) []string {
	if slices.Contains(keys, rolelease.StampKey) {
		return keys
	}
	return append(slices.Clone(keys), rolelease.StampKey)
}

func (b *Bucket) readListed(ctx context.Context, keys []string, fence uint64, listing *rolelease.Listing) error {
	for start := 0; start < len(keys); start += pageKeys {
		keys := keys[start:min(start+pageKeys, len(keys))]
		read := directPage{}
		if b.directGets {
			var err error
			read, err = b.direct(ctx, stampKeys(keys))
			if err != nil && !errors.Is(err, rolelease.ErrNotFound) {
				return err
			}
			if err == nil && read.upTo < fence {
				return fmt.Errorf("jsstore: direct listing reflects %d below fence %d", read.upTo, fence)
			}
		}
		for _, key := range keys {
			if entry, held := read.entries[key]; held {
				listing.Entries = append(listing.Entries, entry)
				continue
			}
			entry, found, err := b.listedEntry(ctx, key, fence)
			if err != nil {
				return err
			}
			if found {
				listing.Entries = append(listing.Entries, entry)
			}
		}
	}
	return nil
}
