package docs

// The spool of a fold whose rows total more than foldBufferBytes (foldRead): the rows one read
// transaction reads, written to a temporary file as it reads them, so the fold replays them from
// that file once the transaction has ended, holding none of them in memory but the one it applies.

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// spoolBuffer is the buffer a spool is written and read back through, so a row of a few bytes
// costs the file no system call of its own.
const spoolBuffer = 64 << 10

// updateSpool is a log's rows as one transaction read them, oldest first, in a temporary file
// (spoolUpdates): each row its length as a uvarint, then its bytes. It holds rows, how many it
// holds, and size, the file's length in bytes.
type updateSpool struct {
	file   *os.File
	rows   int
	size   int64
	logger *slog.Logger
}

// spoolUpdates writes the room's stored updates through version, as q reads them (updatesThroughSQL),
// to a new temporary file in dir, os.TempDir where dir is empty, and hands row each row's version
// as it writes the row. Each row goes from the read's own buffer (pgtype.DriverBytes) to the file,
// through no copy of its own. A spool whose read or write fails, ctx's end included, is removed
// before spoolUpdates returns. logger is the store's (logTo), for a spool that cannot be removed.
func spoolUpdates(ctx context.Context, q store.Queryer, room string, version persistence.Version, dir string, logger *slog.Logger, row func(version int64)) (*updateSpool, error) {
	file, err := os.CreateTemp(dir, "dispatch-fold-*")
	if err != nil {
		return nil, fmt.Errorf("make the spool of document updates: %w", err)
	}
	spool := &updateSpool{file: file, logger: logger}
	keep := false
	defer func() {
		if !keep {
			spool.remove()
		}
	}()
	rows, err := q.Query(ctx, updatesThroughSQL, room, int64(version))
	if err != nil {
		return nil, fmt.Errorf("read document updates: %w", err)
	}
	defer rows.Close()
	writer := bufio.NewWriterSize(file, spoolBuffer)
	var length [binary.MaxVarintLen64]byte
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var rowVersion int64
		var update pgtype.DriverBytes
		if err := rows.Scan(&rowVersion, &update); err != nil {
			return nil, fmt.Errorf("scan document update: %w", err)
		}
		row(rowVersion)
		n := binary.PutUvarint(length[:], uint64(len(update)))
		if _, err := writer.Write(length[:n]); err != nil {
			return nil, fmt.Errorf("spool document update: %w", err)
		}
		if _, err := writer.Write(update); err != nil {
			return nil, fmt.Errorf("spool document update: %w", err)
		}
		spool.rows++
		spool.size += int64(n + len(update))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read document updates: %w", err)
	}
	if err := writer.Flush(); err != nil {
		return nil, fmt.Errorf("spool document updates: %w", err)
	}
	keep = true
	return spool, nil
}

// replay reads the spool's rows back, oldest first, every time it is called (updateSource), each
// into bytes of its own: the fold keeps the first row it is handed until it has read the second
// (fold), and a merge keeps every row (mergedThrough), so no row lands in a buffer a later row
// overwrites. Each pass reads the file from its start, whatever an earlier pass read. It stops with
// ctx's error before any row once ctx has ended, as memoryUpdates does.
func (s *updateSpool) replay(ctx context.Context) updateSource {
	return func(use func([]byte) error) error {
		reader := bufio.NewReaderSize(io.NewSectionReader(s.file, 0, s.size), spoolBuffer)
		for range s.rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			length, err := binary.ReadUvarint(reader)
			if err != nil {
				return fmt.Errorf("read spooled document update: %w", err)
			}
			if length > uint64(s.size) {
				return fmt.Errorf("read spooled document update: a row of %d bytes in a spool of %d", length, s.size)
			}
			update := make([]byte, length)
			if _, err := io.ReadFull(reader, update); err != nil {
				return fmt.Errorf("read spooled document update: %w", err)
			}
			if err := use(update); err != nil {
				return err
			}
		}
		return nil
	}
}

// remove closes the spool's file and removes it, logging a removal that fails.
func (s *updateSpool) remove() {
	name := s.file.Name()
	_ = s.file.Close()
	if err := os.Remove(name); err != nil {
		logTo(s.logger).Warn("dispatch: a document fold's spool could not be removed", "file", name, "error", err)
	}
}
