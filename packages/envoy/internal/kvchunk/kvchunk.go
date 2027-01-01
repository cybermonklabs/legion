package kvchunk

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

const Prefix = "=chunk."

var manifestPrefix = []byte(`{"chunked":`)

const HeaderBytes = 1 << 10

const WriteBound = time.Minute

const Grace = 10 * time.Minute

const readAttempts = 5

var (
	ErrDamaged = errors.New("the chunked record is damaged")
	ErrMoved   = errors.New("the chunked record was rewritten under every read of it")
	errMissing = errors.New("a chunk the manifest names is not there")
)

type Layout struct {
	Generation string `json:"generation"`
	Chunks     int    `json:"chunks"`
	Bytes      int    `json:"bytes"`
	SHA256     string `json:"sha256"`
}

func (l Layout) Chunked() bool { return l.Generation != "" }

func (l Layout) Keys() []string {
	keys := make([]string, l.Chunks)
	for i := range keys {
		keys[i] = l.key(i)
	}
	return keys
}

func (l Layout) key(index int) string { return Prefix + l.Generation + "." + strconv.Itoa(index) }

func IsChunkKey(key string) bool { return strings.HasPrefix(key, Prefix) }

func wellFormed(key string) bool {
	rest, ok := strings.CutPrefix(key, Prefix)
	if !ok {
		return false
	}
	generation, index, ok := strings.Cut(rest, ".")
	if !ok || !validGeneration(generation) || index == "" || (len(index) > 1 && index[0] == '0') {
		return false
	}
	for _, c := range []byte(index) {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func generation(key string) string {
	generation, _, _ := strings.Cut(strings.TrimPrefix(key, Prefix), ".")
	return generation
}

func IsManifest(value []byte) bool { return bytes.HasPrefix(value, manifestPrefix) }

type ReservedKey string

func (key ReservedKey) Error() string {
	return fmt.Sprintf("key %q is under %q, the keys a bucket keeps for the chunks of its records", string(key), Prefix)
}

func (ReservedKey) Is(target error) bool { return target == bus.ErrRefused }

func layOut(record []byte, maxPayload int, view func(room int) ([]byte, error)) ([]byte, Layout, [][]byte, error) {
	whole := maxPayload - HeaderBytes
	if len(record) <= whole {
		return record, Layout{}, nil, nil
	}
	limit := whole*3/4 - HeaderBytes
	if limit <= 0 {
		return nil, Layout{}, nil, fmt.Errorf("%w: the server's max payload of %d bytes leaves no room for a chunk beside %d bytes of headers",
			bus.ErrTooLarge, maxPayload, HeaderBytes)
	}
	sum := sha256.Sum256(record)
	layout := Layout{Generation: rand.Text(), Bytes: len(record), SHA256: hex.EncodeToString(sum[:])}
	chunks := slices.Collect(slices.Chunk(record, limit))
	layout.Chunks = len(chunks)
	member, err := json.Marshal(layout)
	if err != nil {
		return nil, Layout{}, nil, err
	}
	manifest := append(slices.Clone(manifestPrefix), member...)
	object := []byte("{}")
	if view != nil {
		if object, err = view(whole - len(manifest)); err != nil {
			return nil, Layout{}, nil, err
		}
	}
	if len(object) < 2 || object[0] != '{' || object[len(object)-1] != '}' || !json.Valid(object) {
		return nil, Layout{}, nil, fmt.Errorf("the view of a chunked record is no JSON object: %.80q", object)
	}
	if len(object) > 2 {
		manifest = append(append(manifest, ','), object[1:]...)
	} else {
		manifest = append(manifest, '}')
	}
	if len(manifest) > whole {
		return nil, Layout{}, nil, fmt.Errorf("%w: the manifest of a record of %d bytes is %d bytes, past the %d a whole record may take",
			bus.ErrTooLarge, len(record), len(manifest), whole)
	}
	return manifest, layout, chunks, nil
}

const generationLength = 26

func ReadLayout(value []byte) (Layout, error) {
	if !IsManifest(value) {
		return Layout{}, nil
	}
	var manifest struct {
		Chunked *Layout `json:"chunked"`
	}
	if err := json.Unmarshal(value, &manifest); err != nil {
		return Layout{}, fmt.Errorf("%w: decode its manifest: %w", ErrDamaged, err)
	}
	if manifest.Chunked == nil {
		return Layout{}, fmt.Errorf("%w: its manifest names no layout", ErrDamaged)
	}
	layout := *manifest.Chunked
	if !validGeneration(layout.Generation) || layout.Bytes < 1 || layout.Chunks < 1 || layout.Chunks > layout.Bytes || !lowerHex(layout.SHA256, sha256.Size) {
		return Layout{}, fmt.Errorf("%w: its manifest is no write's: %+v", ErrDamaged, layout)
	}
	return layout, nil
}

func validGeneration(generation string) bool {
	if len(generation) != generationLength {
		return false
	}
	for _, c := range []byte(generation) {
		if (c < 'A' || c > 'Z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}

func lowerHex(text string, size int) bool {
	if len(text) != 2*size {
		return false
	}
	for _, c := range []byte(text) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (l Layout) join(chunk func(key string) ([]byte, error)) ([]byte, error) {
	var record []byte
	for index := range l.Chunks {
		value, err := chunk(l.key(index))
		if err != nil {
			return nil, err
		}
		if len(record)+len(value) > l.Bytes {
			return nil, fmt.Errorf("%w: generation %s holds more than %d bytes", ErrDamaged, l.Generation, l.Bytes)
		}
		record = append(record, value...)
	}
	if len(record) != l.Bytes {
		return nil, fmt.Errorf("%w: generation %s holds %d bytes, not %d", ErrDamaged, l.Generation, len(record), l.Bytes)
	}
	if sum := sha256.Sum256(record); hex.EncodeToString(sum[:]) != l.SHA256 {
		return nil, fmt.Errorf("%w: generation %s joins into SHA-256 %x, not %s", ErrDamaged, l.Generation, sum, l.SHA256)
	}
	return record, nil
}

func Read(ctx context.Context, kv bus.KeyValue, key string, value []byte, revision uint64) ([]byte, Layout, uint64, error) {
	record, _, layout, revision, err := ReadHead(ctx, kv, key, value, revision)
	return record, layout, revision, err
}

func ReadHead(ctx context.Context, kv bus.KeyValue, key string, value []byte, revision uint64) (record, head []byte, layout Layout, headRevision uint64, err error) {
	fromLeader := func(key string) (nats.KeyValueEntry, bool, error) {
		return bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, key) })
	}
	for attempt := 1; ; attempt++ {
		layout, err = ReadLayout(value)
		if err != nil {
			return nil, value, Layout{}, revision, err
		}
		if !layout.Chunked() {
			return value, value, layout, revision, nil
		}
		record, err = layout.join(func(chunk string) ([]byte, error) {
			read, answered, err := fromLeader(chunk)
			switch {
			case !answered:
				return nil, fmt.Errorf("read %s from the stream's leader: %w", chunk, err)
			case errors.Is(err, nats.ErrKeyNotFound):
				return nil, fmt.Errorf("%w: the bucket holds no %s", errMissing, chunk)
			case err != nil:
				return nil, err
			}
			return read.Value(), nil
		})
		if errors.Is(err, ErrDamaged) {
			return nil, value, Layout{}, revision, err
		}
		if !errors.Is(err, errMissing) {
			return record, value, layout, revision, err
		}
		latest, answered, readErr := fromLeader(key)
		switch {
		case !answered:
			return nil, nil, Layout{}, 0, fmt.Errorf("read %s again after a chunk was not there: %w", key, readErr)
		case errors.Is(readErr, nats.ErrKeyNotFound):
			return nil, nil, Layout{}, 0, readErr
		case readErr != nil:
			return nil, nil, Layout{}, 0, fmt.Errorf("read %s again after a chunk was not there: %w", key, readErr)
		case latest.Revision() == revision:
			return nil, value, Layout{}, revision, fmt.Errorf("%w: %w", ErrDamaged, err)
		case attempt == readAttempts:
			return nil, nil, Layout{}, 0, fmt.Errorf("read %s: %w (%d reads)", key, ErrMoved, attempt)
		}
		value, revision = latest.Value(), latest.Revision()
	}
}

type Written struct {
	Revision uint64
	Layout   Layout
	Stored   bool
}

type Sent = bus.Sent

func countingOn(kv bus.KeyValue, sent Sent) bus.KeyValue {
	if sent == nil {
		return kv
	}
	return kv.CountingSends(sent)
}

func Write(ctx context.Context, kv bus.KeyValue, key string, record []byte, view func(room int) ([]byte, error), replaced Layout,
	head func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error), now func() time.Time, log *slog.Logger, what string, sent Sent) (Written, error) {
	if IsChunkKey(key) {
		return Written{}, ReservedKey(key)
	}
	maxPayload, answered, err := bus.Bounded(ctx, kv.Conn(), func() (int, error) { return kv.MaxPayload(), nil })
	if !answered {
		return Written{}, fmt.Errorf("write the %s %s: read the server's max payload: %w", what, key, err)
	}
	value, layout, chunks, err := layOut(record, maxPayload, view)
	if err != nil {
		return Written{}, fmt.Errorf("write the %s %s of %d bytes: %w", what, key, len(record), err)
	}
	started := now().Round(0)
	keys := layout.Keys()
	counting := countingOn(kv, sent)
	for index, chunk := range chunks {
		_, answered, err := bus.BoundedOn(ctx, kv, func() (uint64, error) {
			return counting.CreateWithin(ctx, keys[index], chunk)
		})
		if !answered || err != nil {
			if answered {
				Delete(ctx, kv, keys[:index], log, what, key, sent)
			}
			return Written{}, fmt.Errorf("write chunk %d of %d of the %s %s: %w", index+1, len(chunks), what, key, err)
		}
	}
	if took := now().Round(0).Sub(started); took > WriteBound {
		Delete(ctx, kv, keys, log, what, key, sent)
		return Written{}, fmt.Errorf("write the %s %s: its %d chunks took %s, past the %s a write may take before its manifest",
			what, key, len(chunks), took, WriteBound)
	}
	revision, answered, err := bus.BoundedOn(ctx, kv, func() (uint64, error) {
		return head(ctx, counting, value)
	})
	if !answered {
		return Written{}, fmt.Errorf("write the %s %s: %w", what, key, err)
	}
	if bus.IsCASConflict(err) {
		Delete(ctx, kv, keys, log, what, key, sent)
		return Written{}, nil
	}
	if err != nil {
		if Refused(err) {
			Delete(ctx, kv, keys, log, what, key, sent)
		}
		return Written{}, err
	}
	Delete(ctx, kv, replaced.Keys(), log, what, key, sent)
	return Written{Revision: revision, Layout: layout, Stored: true}, nil
}

// Refused says whether err is the server's answer that it stored nothing for a write, or a guard's that
// the write was not sent (bus.GuardedWriteNotAppliedError). Any other error of a write that was sent
// leaves open whether the bucket takes it.
func Refused(err error) bool {
	var refused *nats.APIError
	var notApplied *bus.GuardedWriteNotAppliedError
	return errors.As(err, &refused) || errors.As(err, &notApplied) || errors.Is(err, bus.ErrRefused)
}

func Delete(ctx context.Context, kv bus.KeyValue, chunks []string, log *slog.Logger, what, key string, sent Sent) {
	counting := countingOn(kv, sent)
	for _, chunk := range chunks {
		_, answered, err := bus.BoundedOn(ctx, kv, func() (struct{}, error) {
			return struct{}{}, counting.DeleteWithin(ctx, chunk)
		})
		if !answered || err != nil {
			log.Warn("chunks of a record are left to the store's collection",
				slog.String("record", what), slog.String("key", key), slog.String("chunk", chunk), slog.String("error", fmt.Sprint(err)))
			return
		}
	}
}

func Collect(ctx context.Context, kv bus.KeyValue, chunks []string, sent Sent) (int, error) {
	counting := countingOn(kv, sent)
	for collected, chunk := range chunks {
		if _, answered, err := bus.BoundedOn(ctx, kv, func() (struct{}, error) {
			return struct{}{}, counting.DeleteWithin(ctx, chunk)
		}); !answered || err != nil {
			return collected, fmt.Errorf("collect chunk %s: %w", chunk, err)
		}
	}
	return len(chunks), nil
}
