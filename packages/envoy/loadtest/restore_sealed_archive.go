package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

const (
	archiveHeadLimit    = 64 << 20
	archiveGzip         = 1
	archiveZstd         = 3
	archiveRows         = 1
	archiveLargeObjects = 3
	archivePlaceKnown   = 2
	zstdMagic           = 0xFD2FB528
	zstdRepeatedByte    = 1
)

type archiveIndex struct {
	head   []byte
	blocks []archiveBlock
}

type archiveBlock struct {
	id         int
	name       string
	start, end int64
}

type archiveEntry struct {
	name  string
	holds bool
	start int64
}

type archiveReader struct {
	in  *bufio.Reader
	src io.Reader
	at  int64
	err error
}

func readArchive(in io.Reader) (archiveIndex, error) {
	var head bytes.Buffer
	r := &archiveReader{in: bufio.NewReaderSize(in, 1<<20)}
	r.src = io.TeeReader(r.in, &head)
	compression := r.header()
	entries := r.contents()
	if compression != archiveGzip && compression != archiveZstd {
		r.fail(fmt.Errorf("its rows have the compression %d; this restore reads 1 (gzip) and 3 (zstd) alone, because pg_restore loads a table cut short in another without an error", compression))
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.name, "STATISTICS DATA ") {
			r.fail(errors.New("they hold STATISTICS DATA (pg_dump --statistics), which quotes values of rows, and a sealed dump's contents go to a file"))
		}
	}
	if r.err != nil {
		return archiveIndex{}, fmt.Errorf("its header and table of contents: %w", r.err)
	}
	r.src = r.in
	blocks := r.blocks(entries, compression)
	if r.err != nil {
		return archiveIndex{}, r.err
	}
	return archiveIndex{head: head.Bytes(), blocks: blocks}, nil
}

// readArchivePlaces gives the blocks of an archive in a file by its contents alone, without reading a row. It gives
// none for an archive that pg_dump wrote to a pipe, where it could not go back to write in where each block begins.
func readArchivePlaces(path string) ([]archiveBlock, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	r := &archiveReader{in: bufio.NewReaderSize(f, 1<<20)}
	r.src = r.in
	r.header()
	entries := r.contents()
	if r.err != nil {
		return nil, fmt.Errorf("its header and table of contents: %w", r.err)
	}
	var blocks []archiveBlock
	for id, entry := range entries {
		if entry.start > 0 {
			blocks = append(blocks, archiveBlock{id: id, name: entry.name, start: entry.start, end: info.Size()})
		}
	}
	slices.SortFunc(blocks, func(a, b archiveBlock) int { return cmp.Compare(a.start, b.start) })
	for i := 1; i < len(blocks); i++ {
		blocks[i-1].end = blocks[i].start
	}
	return blocks, nil
}

func (r *archiveReader) fail(err error) {
	switch {
	case r.err != nil:
	case err == io.EOF, err == io.ErrUnexpectedEOF:
		r.err = errors.New("the archive ends early")
	default:
		r.err = err
	}
}

func (r *archiveReader) take(n int) []byte {
	got := make([]byte, n)
	if r.err != nil {
		return got
	}
	read, err := io.ReadFull(r.src, got)
	r.at += int64(read)
	if err != nil {
		r.fail(err)
	}
	return got
}

func (r *archiveReader) number() int {
	got := r.take(5)
	n := int(binary.LittleEndian.Uint32(got[1:]))
	if got[0] != 0 {
		return -n
	}
	return n
}

func (r *archiveReader) text() (string, bool) {
	n := r.number()
	if n < 0 || r.err != nil {
		return "", false
	}
	if r.at+int64(n) > archiveHeadLimit {
		r.fail(fmt.Errorf("they are longer than %d MiB", archiveHeadLimit>>20))
		return "", false
	}
	return string(r.take(n)), true
}

func (r *archiveReader) header() byte {
	magic, version, form := r.take(5), r.take(3), r.take(4)
	switch {
	case r.err != nil:
	case string(magic) != "PGDMP":
		r.fail(errors.New("it is no custom-format archive of pg_dump"))
	case version[0] != 1 || version[1] != 16:
		r.fail(fmt.Errorf("the archive version is %d.%d; this restore reads 1.16 alone, which PostgreSQL 17 and 18 write", version[0], version[1]))
	case form[0] != 4 || form[1] != 8 || form[2] != 1:
		r.fail(fmt.Errorf("integers of %d bytes, offsets of %d and format %d; this restore reads 4, 8 and the custom format, 1", form[0], form[1], form[2]))
	}
	for range 7 {
		r.number()
	}
	for range 3 {
		r.text()
	}
	return form[3]
}

func (r *archiveReader) contents() map[int]archiveEntry {
	entries := map[int]archiveEntry{}
	count := r.number()
	for i := 0; i < count && r.err == nil; i++ {
		id, dumped := r.number(), r.number()
		for range 2 {
			r.text()
		}
		tag, _ := r.text()
		kind, _ := r.text()
		r.number()
		for range 3 {
			r.text()
		}
		schema, _ := r.text()
		for range 2 {
			r.text()
		}
		r.number()
		for range 2 {
			r.text()
		}
		for more := true; more; {
			_, more = r.text()
		}
		place := r.take(9)
		entry := archiveEntry{name: kind + " " + schema + " " + tag, holds: dumped != 0 || kind == "TABLE DATA"}
		if place[0] == archivePlaceKnown {
			entry.start = int64(binary.LittleEndian.Uint64(place[1:]))
		}
		entries[id] = entry
	}
	return entries
}

func (r *archiveReader) blocks(entries map[int]archiveEntry, compression byte) []archiveBlock {
	var blocks []archiveBlock
	seen := map[int]bool{}
	before := "the table of contents"
	for r.err == nil {
		start := r.at
		kind, err := r.in.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			r.fail(err)
			break
		}
		r.at++
		id := r.number()
		entry, listed := entries[id]
		switch {
		case r.err != nil:
			r.err = fmt.Errorf("the block after %s: %w", before, r.err)
		case kind == archiveLargeObjects:
			r.fail(fmt.Errorf("the block after %s holds large objects, which this restore does not load", before))
		case kind != archiveRows:
			r.fail(fmt.Errorf("after %s stands no block of rows: its type is %d", before, kind))
		case !listed:
			r.fail(fmt.Errorf("the block after %s has the id %d, which the table of contents does not list", before, id))
		case !entry.holds:
			r.fail(fmt.Errorf("a block of rows has the id %d, which is %s's", id, entry.name))
		case seen[id]:
			r.fail(fmt.Errorf("%s has two blocks", entry.name))
		default:
			if r.rows(compression); r.err != nil {
				r.err = fmt.Errorf("the block of %s is not whole: %w", entry.name, r.err)
			}
		}
		seen[id], before = true, "the block of "+entry.name
		blocks = append(blocks, archiveBlock{id: id, name: entry.name, start: start, end: r.at})
	}
	for _, id := range sortedKeys(entries) {
		if entries[id].holds && !seen[id] {
			r.fail(fmt.Errorf("%s has no block", entries[id].name))
		}
	}
	return blocks
}

func (r *archiveReader) rows(compression byte) {
	chunks := &archiveChunks{r: r}
	if compression == archiveZstd {
		if err := readZstdFrame(chunks); err != nil {
			r.fail(err)
		}
		return
	}
	if _, err := io.Copy(io.Discard, chunks); err != nil {
		r.fail(err)
	}
}

type archiveChunks struct {
	r     *archiveReader
	left  int
	ended bool
}

func (c *archiveChunks) Read(p []byte) (int, error) {
	for c.left == 0 && !c.ended {
		c.left = c.r.number()
		if c.left < 0 {
			c.r.fail(errors.New("a length in it is below 0"))
		}
		if c.r.err != nil {
			return 0, c.r.err
		}
		c.ended = c.left == 0
	}
	if c.ended {
		return 0, io.EOF
	}
	n, err := c.r.in.Read(p[:min(len(p), c.left)])
	c.left -= n
	c.r.at += int64(n)
	if err != nil {
		c.r.fail(err)
		return n, c.r.err
	}
	return n, nil
}

func readZstdFrame(in io.Reader) error {
	early := errors.New("its compressed rows end early")
	var start [5]byte
	if _, err := io.ReadFull(in, start[:]); err != nil {
		return early
	}
	if binary.LittleEndian.Uint32(start[:4]) != zstdMagic {
		return errors.New("its rows are not compressed by zstd, as the header says")
	}
	form := start[4]
	contentSize, oneSegment, checksum := form>>6, form&0x20 != 0, form&4 != 0
	fields := [4]int64{0, 1, 2, 4}[form&3] + [4]int64{0, 2, 4, 8}[contentSize]
	if !oneSegment || contentSize == 0 {
		fields++
	}
	if _, err := io.CopyN(io.Discard, in, fields); err != nil {
		return early
	}
	for last := false; !last; {
		var block [4]byte
		if _, err := io.ReadFull(in, block[:3]); err != nil {
			return early
		}
		header := binary.LittleEndian.Uint32(block[:])
		size := int64(header >> 3)
		if header>>1&3 == zstdRepeatedByte {
			size = 1
		}
		if _, err := io.CopyN(io.Discard, in, size); err != nil {
			return early
		}
		last = header&1 != 0
	}
	if checksum {
		if _, err := io.CopyN(io.Discard, in, 4); err != nil {
			return early
		}
	}
	if n, err := io.Copy(io.Discard, in); err != nil || n > 0 {
		return errors.New("bytes stand after its compressed rows")
	}
	return nil
}
