package envoyload

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	keptArchive  = ".tar.zst"
	keptJob      = "job.json"
	keptAttempts = "attempts.json"
	keptSums     = "sums.json"
	keptLines    = "lines.json"
	keptWindow   = 64 << 20
)

type keptParts map[string][]byte

func (p keptParts) ReadObject(_ context.Context, object, _ string) ([]byte, error) {
	data, kept := p[object]
	if !kept {
		return nil, fmt.Errorf("%s: %w", object, fs.ErrNotExist)
	}
	return data, nil
}

func (p keptParts) SumObject(_ context.Context, object, generation string) (ObjectRef, error) {
	if data, kept := p[object]; kept {
		return sumOf(object, generation, data), nil
	}
	var sums []ObjectRef
	if data, kept := p[keptSums]; kept {
		if err := json.Unmarshal(data, &sums); err != nil {
			return ObjectRef{}, fmt.Errorf("%s: %w", keptSums, err)
		}
	}
	at := slices.IndexFunc(sums, func(sum ObjectRef) bool { return sum.Object == object && sum.ObjectGeneration == generation })
	if at < 0 {
		return ObjectRef{}, fmt.Errorf("%s: %w", object, fs.ErrNotExist)
	}
	return sums[at], nil
}

// FindLines finds what the archive kept of a process's output in place of the whole: the lines that
// the judge which made the archive looked for.
func (p keptParts) FindLines(_ context.Context, refs []ObjectRef, wanted func(DriveLogLine) bool) ([]DriveLogLine, error) {
	var kept map[string][]DriveLogLine
	if data, held := p[keptLines]; held {
		if err := json.Unmarshal(data, &kept); err != nil {
			return nil, fmt.Errorf("%s: %w", keptLines, err)
		}
	}
	lines, held := kept[outputName(refs)]
	if !held {
		return nil, fmt.Errorf("%s: %w", outputName(refs), fs.ErrNotExist)
	}
	return slices.DeleteFunc(lines, func(l DriveLogLine) bool { return !wanted(l) }), nil
}

func outputName(refs []ObjectRef) string {
	if len(refs) == 0 {
		return ""
	}
	return refs[0].Object
}

func sumOf(object, generation string, data []byte) ObjectRef {
	return ObjectRef{Object: object, Bytes: uint64(len(data)), SHA256: sha256Hex(data), ObjectGeneration: generation}
}

func (keptParts) ListObjects(context.Context, string) ([]ObjectInfo, error) {
	return nil, errors.ErrUnsupported
}

func (p keptParts) end() []byte {
	if end, kept := p[resultsObject]; kept {
		return end
	}
	return p[failedObject]
}

func readKept(file string) (keptParts, error) {
	packed, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = packed.Close() }()
	unpacked, err := zstd.NewReader(packed)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	defer unpacked.Close()
	parts := keptParts{}
	for entries := tar.NewReader(unpacked); ; {
		entry, err := entries.Next()
		if errors.Is(err, io.EOF) {
			return parts, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if entry.Typeflag != tar.TypeReg {
			continue
		}
		if parts[path.Clean(entry.Name)], err = io.ReadAll(entries); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", file, entry.Name, err)
		}
	}
}

func keptBeside(record string) (keptParts, error) {
	parts, err := readKept(strings.TrimSuffix(record, filepath.Ext(record)) + keptArchive)
	if errors.Is(err, fs.ErrNotExist) {
		return keptParts{}, nil
	}
	return parts, err
}

func (p keptParts) write(file string) (err error) {
	out, err := os.Create(file)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	packed, err := zstd.NewWriter(out, zstd.WithEncoderLevel(zstd.SpeedBestCompression), zstd.WithWindowSize(keptWindow))
	if err != nil {
		return err
	}
	entries := tar.NewWriter(packed)
	for _, name := range slices.Sorted(maps.Keys(p)) {
		if err := entries.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(p[name]))}); err != nil {
			return err
		}
		if _, err := entries.Write(p[name]); err != nil {
			return err
		}
	}
	return errors.Join(entries.Close(), packed.Close())
}

type keptReads struct {
	ObjectReader
	mu    sync.Mutex
	parts keptParts
	sums  map[string]ObjectRef
	lines map[string][]DriveLogLine
}

func keepReads(store ObjectReader, job []byte, state *RunState) (*keptReads, error) {
	own, err := readJobFields(job)
	if err != nil {
		return nil, err
	}
	return &keptReads{ObjectReader: store, sums: map[string]ObjectRef{}, lines: map[string][]DriveLogLine{}, parts: keptParts{keptJob: encodedLine(own), keptAttempts: encodedLine(attemptNames(state))}}, nil
}

func encodedLine(value any) []byte { return append(workloadRaw(value), '\n') }

func (k *keptReads) ReadObject(ctx context.Context, object, generation string) ([]byte, error) {
	data, err := k.ObjectReader.ReadObject(ctx, object, generation)
	if err == nil {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.parts[object] = data
	}
	return data, err
}

func (k *keptReads) SumObject(ctx context.Context, object, generation string) (ObjectRef, error) {
	data, err := k.ObjectReader.ReadObject(ctx, object, generation)
	if err != nil {
		return ObjectRef{}, err
	}
	sum := sumOf(object, generation, data)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.sums[object] = sum
	return sum, nil
}

func (k *keptReads) FindLines(ctx context.Context, refs []ObjectRef, wanted func(DriveLogLine) bool) ([]DriveLogLine, error) {
	lines, err := findLines(ctx, k.ObjectReader, refs, wanted)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	all := slices.SortedStableFunc(slices.Values(slices.Concat(k.lines[outputName(refs)], lines)), func(a, b DriveLogLine) int { return a.Line - b.Line })
	k.lines[outputName(refs)] = slices.CompactFunc(all, func(a, b DriveLogLine) bool { return a.Line == b.Line })
	return lines, nil
}

func (k *keptReads) write(file string) error {
	if len(k.lines) > 0 {
		k.parts[keptLines] = encodedLine(k.lines)
	}
	if len(k.sums) > 0 {
		k.parts[keptSums] = encodedLine(slices.SortedFunc(maps.Values(k.sums), func(a, b ObjectRef) int { return strings.Compare(a.Object, b.Object) }))
	}
	return k.parts.write(file)
}
