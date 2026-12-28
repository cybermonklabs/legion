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

	"github.com/klauspost/compress/zstd"
)

const (
	keptArchive  = ".tar.zst"
	keptJob      = "job.json"
	keptAttempts = "attempts.json"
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
	parts keptParts
}

func keepReads(store ObjectReader, job []byte, state *RunState) (keptReads, error) {
	attempts, err := json.Marshal(attemptNames(state))
	return keptReads{store, keptParts{keptJob: job, keptAttempts: attempts}}, err
}

func (k keptReads) ReadObject(ctx context.Context, object, generation string) ([]byte, error) {
	data, err := k.ObjectReader.ReadObject(ctx, object, generation)
	if err == nil {
		k.parts[object] = data
	}
	return data, err
}
