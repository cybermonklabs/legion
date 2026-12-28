package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
)

const (
	dumpOffsetNotSet  = 1
	dumpOffsetSet     = 2
	dumpOffsetNoData  = 3
	dumpBlockData     = 1
	dumpArchiveCustom = 1
)

type dumpOffsetFill struct {
	Entries    int
	DataBlocks int
	Filled     int
}

type dumpTOCSlot struct {
	at    int64
	state byte
}

type countingReader struct {
	r   *bufio.Reader
	pos int64
}

func (c *countingReader) byte() (byte, error) {
	b, err := c.r.ReadByte()
	if err == nil {
		c.pos++
	}
	return b, err
}

func (c *countingReader) bytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	read, err := io.ReadFull(c.r, buf)
	c.pos += int64(read)
	return buf, err
}

func (c *countingReader) skip(n int64) error {
	for n > 0 {
		step := min(n, 1<<30)
		done, err := c.r.Discard(int(step))
		c.pos += int64(done)
		if err != nil {
			return err
		}
		n -= step
	}
	return nil
}

func (c *countingReader) num(intSize int) (int64, error) {
	sign, err := c.byte()
	if err != nil {
		return 0, err
	}
	raw, err := c.bytes(intSize)
	if err != nil {
		return 0, err
	}
	var v int64
	for i := intSize - 1; i >= 0; i-- {
		v = v<<8 | int64(raw[i])
	}
	if sign != 0 {
		v = -v
	}
	return v, nil
}

func (c *countingReader) text(intSize int) (string, bool, error) {
	n, err := c.num(intSize)
	if err != nil || n < 0 {
		return "", false, err
	}
	raw, err := c.bytes(int(n))
	return string(raw), true, err
}

// fillDumpOffsets writes into the TOC of the custom-format archive at path each data entry's
// offset, which pg_dump leaves unset when it writes to a stream; pg_restore --jobs reads the
// archive once per entry without them. In version 1.16 (PostgreSQL 18) an entry's offset is a
// state byte and 8 bytes, and a data block is a kind byte, the entry's dump id and chunks, each a
// length and that many bytes, ending at a length of 0. It walks the archive once and writes only
// the offset fields, so no byte moves. With write false it only checks that every data entry's
// block is found. An archive whose data entries all hold an offset is left as it is.
func fillDumpOffsets(path string, write bool) (dumpOffsetFill, error) {
	var fill dumpOffsetFill
	f, err := os.Open(path)
	if err != nil {
		return fill, err
	}
	defer func() { _ = f.Close() }()
	r := &countingReader{r: bufio.NewReaderSize(f, 4<<20)}
	fail := func(format string, args ...any) (dumpOffsetFill, error) {
		return fill, fmt.Errorf("the archive %s: "+format, append([]any{path}, args...)...)
	}
	head, err := r.bytes(11)
	if err != nil {
		return fail("has no header: %v", err)
	}
	if string(head[:5]) != "PGDMP" {
		return fail("is no pg_dump archive")
	}
	major, minor, intSize, offSize, format := head[5], head[6], int(head[8]), int(head[9]), head[10]
	if major != 1 || minor != 16 || format != dumpArchiveCustom || offSize != 8 || intSize < 1 || intSize > 8 {
		return fail("is archive version %d.%d, format %d, with %d-byte ints and %d-byte offsets; the repair reads only version 1.16 of the custom format with 8-byte offsets", major, minor, format, intSize, offSize)
	}
	if _, err := r.byte(); err != nil {
		return fail("ends in its header: %v", err)
	}
	for range 7 {
		if _, err := r.num(intSize); err != nil {
			return fail("ends in its header: %v", err)
		}
	}
	for range 3 {
		if _, _, err := r.text(intSize); err != nil {
			return fail("ends in its header: %v", err)
		}
	}
	count, err := r.num(intSize)
	if err != nil || count < 0 {
		return fail("has no TOC count: %v", err)
	}
	slots := make(map[int64]dumpTOCSlot, count)
	names := make(map[int64]string, count)
	for range count {
		id, err := r.num(intSize)
		if err != nil {
			return fail("ends in its TOC: %v", err)
		}
		if _, err := r.num(intSize); err != nil {
			return fail("ends in its TOC: %v", err)
		}
		var tag, desc string
		for i := range 4 {
			s, _, err := r.text(intSize)
			if err != nil {
				return fail("ends in its TOC: %v", err)
			}
			switch i {
			case 2:
				tag = s
			case 3:
				desc = s
			}
		}
		if _, err := r.num(intSize); err != nil {
			return fail("ends in its TOC: %v", err)
		}
		for range 6 {
			if _, _, err := r.text(intSize); err != nil {
				return fail("ends in its TOC: %v", err)
			}
		}
		if _, err := r.num(intSize); err != nil {
			return fail("ends in its TOC: %v", err)
		}
		for range 2 {
			if _, _, err := r.text(intSize); err != nil {
				return fail("ends in its TOC: %v", err)
			}
		}
		for {
			_, ok, err := r.text(intSize)
			if err != nil {
				return fail("ends in its TOC: %v", err)
			}
			if !ok {
				break
			}
		}
		at := r.pos
		state, err := r.byte()
		if err != nil {
			return fail("ends in its TOC: %v", err)
		}
		if state != dumpOffsetNotSet && state != dumpOffsetSet && state != dumpOffsetNoData {
			return fail("gives entry %d (%s %s) the offset state %d, which the repair does not know", id, desc, tag, state)
		}
		if err := r.skip(int64(offSize)); err != nil {
			return fail("ends in its TOC: %v", err)
		}
		slots[id] = dumpTOCSlot{at: at, state: state}
		names[id] = desc + " " + tag
		fill.Entries++
	}
	unset := 0
	for _, slot := range slots {
		if slot.state == dumpOffsetNotSet {
			unset++
		}
	}
	if unset == 0 {
		return fill, nil
	}
	found := make(map[int64]int64, unset)
	for {
		at := r.pos
		kind, err := r.byte()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fail("cannot be read at byte %d: %v", at, err)
		}
		if kind != dumpBlockData {
			return fail("holds a block of kind %d at byte %d; the repair reads only table data (kind %d)", kind, at, dumpBlockData)
		}
		id, err := r.num(intSize)
		if err != nil {
			return fail("ends in the block at byte %d: %v", at, err)
		}
		slot, ok := slots[id]
		if !ok || slot.state == dumpOffsetNoData {
			return fail("holds a data block at byte %d for entry %d, which its TOC gives no data", at, id)
		}
		if _, twice := found[id]; twice {
			return fail("holds two data blocks for entry %d (%s)", id, names[id])
		}
		found[id] = at
		for {
			n, err := r.num(intSize)
			if err != nil {
				return fail("ends in the data of entry %d (%s): %v", id, names[id], err)
			}
			if n == 0 {
				break
			}
			if n < 0 {
				return fail("gives entry %d (%s) a chunk of length %d", id, names[id], n)
			}
			if err := r.skip(n); err != nil {
				return fail("ends in the data of entry %d (%s): %v", id, names[id], err)
			}
		}
	}
	fill.DataBlocks = len(found)
	for id, slot := range slots {
		if slot.state == dumpOffsetNotSet {
			if _, ok := found[id]; !ok {
				return fail("has no data block for entry %d (%s), whose TOC says it has data", id, names[id])
			}
		}
	}
	if !write {
		return fill, nil
	}
	out, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return fill, err
	}
	field := make([]byte, 1+offSize)
	field[0] = dumpOffsetSet
	for id, at := range found {
		for i := range offSize {
			field[1+i] = byte(at >> (8 * i))
		}
		if _, err := out.WriteAt(field, slots[id].at); err != nil {
			_ = out.Close()
			return fill, fmt.Errorf("write the offset of entry %d (%s) into %s: %w", id, names[id], path, err)
		}
		fill.Filled++
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return fill, err
	}
	return fill, out.Close()
}

func fillDumpPartOffsets(dir string, m *dumpManifest, logger *log.Logger) (int64, error) {
	var parts []string
	for _, step := range m.Load {
		if step.Section != "" && !slices.Contains(parts, step.Part) {
			parts = append(parts, step.Part)
		}
	}
	var filled int64
	for _, part := range parts {
		fill, err := fillDumpOffsets(filepath.Join(dir, filepath.FromSlash(part)), true)
		if err != nil {
			return filled, err
		}
		logger.Printf("offsets of %s: %d TOC entries, %d data blocks found, %d offsets written", part, fill.Entries, fill.DataBlocks, fill.Filled)
		filled += int64(fill.Filled)
	}
	return filled, nil
}
