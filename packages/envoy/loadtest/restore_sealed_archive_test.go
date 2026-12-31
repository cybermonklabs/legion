package main

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type archiveTestEntry struct {
	id        int
	kind, tag string
}

var archiveTestEntries = []archiveTestEntry{
	{2, "TABLE", "items"}, {3, "TABLE DATA", "items"}, {4, "TABLE DATA", "notes"}, {5, "SEQUENCE SET", "items_id_seq"},
}

func archiveTestNumber(n int) []byte {
	sign := byte(0)
	if n < 0 {
		sign, n = 1, -n
	}
	return binary.LittleEndian.AppendUint32([]byte{sign}, uint32(n))
}

func archiveTestText(s string) []byte {
	return append(archiveTestNumber(len(s)), s...)
}

func archiveTestHead(minor, compression byte, entries ...archiveTestEntry) []byte {
	out := []byte{'P', 'G', 'D', 'M', 'P', 1, minor, 0, 4, 8, 1, compression}
	for _, n := range []int{0, 0, 3, 19, 11, 126, 0} {
		out = append(out, archiveTestNumber(n)...)
	}
	for _, s := range []string{"dispatch", "18.1", "18.1"} {
		out = append(out, archiveTestText(s)...)
	}
	out = append(out, archiveTestNumber(len(entries))...)
	for _, e := range entries {
		dumped := 0
		if e.kind == "TABLE DATA" {
			dumped = 1
		}
		for _, field := range [][]byte{
			archiveTestNumber(e.id), archiveTestNumber(dumped), archiveTestText("0"), archiveTestText("0"),
			archiveTestText(e.tag), archiveTestText(e.kind), archiveTestNumber(3),
			archiveTestText(""), archiveTestText(""), archiveTestNumber(-1),
			archiveTestText("public"), archiveTestText(""), archiveTestText("heap"), archiveTestNumber('r'),
			archiveTestText("owner"), archiveTestText("false"), archiveTestText("1"), archiveTestNumber(-1), make([]byte, 9),
		} {
			out = append(out, field...)
		}
	}
	return out
}

func archiveTestBlock(kind byte, id int, rows []byte) []byte {
	out := append([]byte{kind}, archiveTestNumber(id)...)
	for chunk := range slices.Chunk(rows, 7) {
		out = append(append(out, archiveTestNumber(len(chunk))...), chunk...)
	}
	return append(out, archiveTestNumber(0)...)
}

func archiveTestFrame(rows string) []byte {
	out := binary.LittleEndian.AppendUint32(nil, zstdMagic)
	out = append(out, 0x04, 0x00)
	half := len(rows) / 2
	for i, block := range []string{rows[:half], rows[half:]} {
		header := binary.LittleEndian.AppendUint32(nil, uint32(len(block)<<3|i))
		out = append(append(out, header[:3]...), block...)
	}
	return append(out, 0, 0, 0, 0)
}

func archiveTestGzip(t *testing.T, rows string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zlib.NewWriter(&out)
	if _, err := w.Write([]byte(rows)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// TestAnArchivesIndexNamesTheBytesOfEachTablesRows: the index holds the bytes up to the end of the
// table of contents, and for each block of rows its table and its first and last byte, in either
// compression that the restore reads.
func TestAnArchivesIndexNamesTheBytesOfEachTablesRows(t *testing.T) {
	t.Parallel()
	for compression, rows := range map[byte][]byte{
		archiveZstd: archiveTestFrame("1\tone\n2\ttwo\n\\.\n\n\n"),
		archiveGzip: archiveTestGzip(t, "1\tone\n2\ttwo\n\\.\n\n\n"),
	} {
		head := archiveTestHead(16, compression, archiveTestEntries...)
		notes, items := archiveTestBlock(archiveRows, 4, rows), archiveTestBlock(archiveRows, 3, rows)
		got, err := readArchive(bytes.NewReader(slices.Concat(head, notes, items)))
		if err != nil {
			t.Fatalf("compression %d: %v", compression, err)
		}
		first, second := int64(len(head)), int64(len(head)+len(notes))
		want := archiveIndex{head: head, blocks: []archiveBlock{
			{id: 4, name: "TABLE DATA public notes", start: first, end: second},
			{id: 3, name: "TABLE DATA public items", start: second, end: second + int64(len(items))},
		}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("compression %d: the index is %+v, want %+v", compression, got, want)
		}
	}
}

// TestAnArchiveCutAtAnyByteIsRefused reads an archive cut after each of its bytes.
func TestAnArchiveCutAtAnyByteIsRefused(t *testing.T) {
	t.Parallel()
	rows := archiveTestFrame("1\tone\n2\ttwo\n\\.\n\n\n")
	whole := slices.Concat(archiveTestHead(16, archiveZstd, archiveTestEntries...), archiveTestBlock(archiveRows, 3, rows), archiveTestBlock(archiveRows, 4, rows))
	if _, err := readArchive(bytes.NewReader(whole)); err != nil {
		t.Fatalf("the whole archive: %v", err)
	}
	for n := range whole {
		if _, err := readArchive(bytes.NewReader(whole[:n])); err == nil {
			t.Errorf("the archive cut after %d of %d bytes passes", n, len(whole))
		}
	}
}

// TestAnArchiveWhoseRowsTheRestoreCannotPlaceIsRefused: each refusal says what the archive holds,
// and names the table that it concerns.
func TestAnArchiveWhoseRowsTheRestoreCannotPlaceIsRefused(t *testing.T) {
	t.Parallel()
	head := archiveTestHead(16, archiveZstd, archiveTestEntries...)
	rows := archiveTestFrame("1\tone\n2\ttwo\n\\.\n\n\n")
	items, notes := archiveTestBlock(archiveRows, 3, rows), archiveTestBlock(archiveRows, 4, rows)
	for _, tc := range []struct {
		name    string
		archive []byte
		want    string
	}{
		{"another file", []byte("create table items (id integer);\n"), "no custom-format archive"},
		{"version 1.15", archiveTestHead(15, archiveZstd), "the archive version is 1.15"},
		{"uncompressed", archiveTestHead(16, 0), "its rows have the compression 0"},
		{"lz4", archiveTestHead(16, 2), "its rows have the compression 2"},
		{"statistics", archiveTestHead(16, archiveZstd, archiveTestEntry{6, "STATISTICS DATA", "items"}), "STATISTICS DATA"},
		{"no block", slices.Concat(head, items), "TABLE DATA public notes has no block"},
		{"two blocks", slices.Concat(head, items, notes, items), "TABLE DATA public items has two blocks"},
		{"an unknown id", slices.Concat(head, items, archiveTestBlock(archiveRows, 9, rows)), "has the id 9, which the table of contents does not list"},
		{"a sequence's id", slices.Concat(head, archiveTestBlock(archiveRows, 5, rows)), "has the id 5, which is SEQUENCE SET public items_id_seq's"},
		{"large objects", slices.Concat(head, items, archiveTestBlock(archiveLargeObjects, 4, rows)), "the block after the block of TABLE DATA public items holds large objects"},
		{"another type", slices.Concat(head, items, []byte("junk junk")), "its type is 106"},
		{"a cut frame in a whole block", slices.Concat(head, items, archiveTestBlock(archiveRows, 4, rows[:len(rows)-6])), "the block of TABLE DATA public notes is not whole: its compressed rows end early"},
		{"bytes after the frame", slices.Concat(head, items, archiveTestBlock(archiveRows, 4, append(slices.Clone(rows), 1))), "the block of TABLE DATA public notes is not whole: bytes stand after"},
		{"plain rows", slices.Concat(head, archiveTestBlock(archiveRows, 3, []byte("1\tone\n"))), "the block of TABLE DATA public items is not whole: its rows are not compressed by zstd"},
		{"a length below 0", slices.Concat(head, []byte{archiveRows}, archiveTestNumber(3), archiveTestNumber(-5)), "the block of TABLE DATA public items is not whole: a length in it is below 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := readArchive(bytes.NewReader(tc.archive)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the archive gives %v, want %q", err, tc.want)
			}
		})
	}
}
