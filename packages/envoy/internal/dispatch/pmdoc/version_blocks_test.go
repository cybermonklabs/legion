package pmdoc

import (
	"reflect"
	"testing"
)

func TestVersionBlocksCutStoredUTF8Bytes(t *testing.T) {
	t.Parallel()
	tree, err := Parse("Ü first.\n\nSecond 中文.\n\n- [ ] Work\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	blocks, held := layout.VersionBlocks(markdown)
	if !held {
		t.Fatal("the rendering recorded no blocks")
	}
	decoded, err := DecodeVersionBlocks(blocks.Encode())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Ü first.", "Second 中文.", "- [ ] Work"}
	if decoded.Blocks() != len(want) {
		t.Fatalf("blocks=%d", decoded.Blocks())
	}
	for index, text := range want {
		from, length := decoded.Cut(index)
		if markdown[from:from+length] != text {
			t.Fatalf("cut %d=%q want %q", index, markdown[from:from+length], text)
		}
	}
	if _, held := layout.VersionBlocks(markdown + "wrong"); held {
		t.Fatal("another rendering accepted")
	}
}

func TestVersionBlocksRefuseMalformedRanges(t *testing.T) {
	t.Parallel()
	for _, bad := range []struct {
		ends, spreads []byte
		flags         int16
	}{
		{ends: []byte{0x80}},
		{ends: []byte{1, 1}},
		{ends: []byte{1}, spreads: []byte{1}},
		{ends: []byte{1}, flags: -1},
		{ends: []byte{1}, flags: 256},
	} {
		if _, err := DecodeVersionBlocks(bad.ends, bad.spreads, bad.flags); err == nil {
			t.Fatalf("malformed blocks accepted: %+v", bad)
		}
	}
	for _, bad := range [][]byte{{0x80}, {0, 0}, {0xff, 0xff, 0xff, 0xff, 0x7f}} {
		if _, err := DecodeOrdinals(bad); err == nil {
			t.Fatalf("malformed ordinals %x accepted", bad)
		}
	}
	want := []int{0, 2, 130}
	got, err := DecodeOrdinals(EncodeOrdinals(want))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ordinals=%v error=%v", got, err)
	}
}
