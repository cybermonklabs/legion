// Package cloudrecords reads the merge controller's immutable test receipts from Cloud Storage.
package cloudrecords

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/weeklyred"
)

const (
	receiptFile     = "run-record.json"
	maxReceiptBytes = 32 << 20
)

type Location struct{ bucket, prefix string }

func ParseLocation(raw string) (Location, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "gs" || u.Hostname() == "" || u.Host != u.Hostname() || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return Location{}, errors.New("expected a gs://bucket/prefix location")
	}
	prefix := strings.Trim(u.Path, "/")
	for segment := range strings.SplitSeq(prefix, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return Location{}, errors.New("invalid Cloud Storage object prefix")
		}
	}
	return Location{bucket: u.Host, prefix: prefix + "/"}, nil
}

// Reader owns a read-only client. CredentialsFile is the deployment's workload identity configuration.
// The client opens on the first read so a credential failure reaches the gate's status.
type Reader struct {
	Receipts, Fixes Location
	CredentialsFile string
	mu              sync.Mutex
	client          *storage.Client
}

func (r *Reader) open(ctx context.Context) (*storage.Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client != nil {
		return r.client, nil
	}
	client, err := storage.NewClient(ctx, option.WithScopes(storage.ScopeReadOnly), option.WithCredentialsFile(r.CredentialsFile))
	if err != nil {
		return nil, fmt.Errorf("open weekly evidence reader: %w", err)
	}
	r.client = client
	return r.client, nil
}

func (r *Reader) ReadRecords(ctx context.Context, seen map[string]time.Time) ([]weeklyred.Record, error) {
	client, err := r.open(ctx)
	if err != nil {
		return nil, err
	}
	bucket := client.Bucket(r.Receipts.bucket)
	objects := bucket.Objects(ctx, &storage.Query{Prefix: r.Receipts.prefix})
	var records []weeklyred.Record
	var failures []error
	found := 0
	var latestListed time.Time
	for {
		attrs, err := objects.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("list weekly receipts: %w", err))
			break
		}
		id, file, ok := strings.Cut(strings.TrimPrefix(attrs.Name, r.Receipts.prefix), "/")
		if !ok || id == "" || file != receiptFile {
			continue
		}
		found++
		if attrs.Created.After(latestListed) {
			latestListed = attrs.Created
		}
		if previous, exists := seen[id]; exists {
			if !previous.Equal(attrs.Created) {
				failures = append(failures, fmt.Errorf("weekly receipt %s was replaced", id))
			}
			continue
		}
		record, err := readReceipt(ctx, bucket, id, attrs)
		if err != nil {
			failures = append(failures, err)
		}
		if record.ID != "" {
			records = append(records, record)
		}
	}
	if found == 0 {
		failures = append(failures, errors.New("no weekly run-record.json objects were listed"))
	}
	for _, previous := range seen {
		if previous.After(latestListed) {
			failures = append(failures, errors.New("the latest recorded weekly receipt is missing"))
			break
		}
	}
	return records, errors.Join(failures...)
}

func readReceipt(ctx context.Context, bucket *storage.BucketHandle, id string, attrs *storage.ObjectAttrs) (weeklyred.Record, error) {
	if !usableObject(attrs) || attrs.Created.IsZero() {
		return weeklyred.Record{}, fmt.Errorf("weekly receipt %s has invalid size, generation or creation time", id)
	}
	object, err := bucket.Object(attrs.Name).Generation(attrs.Generation).NewReader(ctx)
	if err != nil {
		return weeklyred.Record{}, fmt.Errorf("read weekly receipt %s: %w", id, err)
	}
	defer object.Close()
	return weeklyred.ReadRecord(id, attrs.Created, object)
}

func (r *Reader) ReadFix(ctx context.Context, candidate weeklyred.Candidate, version int64) (weeklyred.Proof, error) {
	if r.Fixes.bucket == "" || !commitID(candidate.Base) || !commitID(candidate.Tree) || version < 1 {
		return weeklyred.Proof{}, errors.New("no trusted fix object location for the candidate")
	}
	client, err := r.open(ctx)
	if err != nil {
		return weeklyred.Proof{}, err
	}
	name := r.Fixes.prefix + candidate.Base + "/" + candidate.Tree + "/" + strconv.FormatInt(version, 10) + "/fix-record.json"
	handle := client.Bucket(r.Fixes.bucket).Object(name)
	attrs, err := handle.Attrs(ctx)
	if err != nil {
		return weeklyred.Proof{}, err
	}
	if !usableObject(attrs) {
		return weeklyred.Proof{}, errors.New("fix evidence has invalid size or generation")
	}
	object, err := handle.Generation(attrs.Generation).NewReader(ctx)
	if err != nil {
		return weeklyred.Proof{}, err
	}
	defer object.Close()
	return weeklyred.ReadProof(object)
}

func usableObject(attrs *storage.ObjectAttrs) bool {
	return attrs.Generation > 0 && attrs.Size > 0 && attrs.Size <= maxReceiptBytes
}

func commitID(sha string) bool {
	if len(sha) != 40 {
		return false
	}
	_, err := hex.DecodeString(sha)
	return err == nil
}
