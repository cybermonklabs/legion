package conflicts

import (
	"bufio"
	"strings"
	"testing"
)

func TestExactDiffFrameRejectsMalformedOutput(t *testing.T) {
	t.Parallel()
	pair := strings.Repeat("a", 40) + " " + strings.Repeat("b", 40) + "\n"
	otherPair := strings.Repeat("b", 40) + " " + strings.Repeat("a", 40) + "\n"
	meta := "100644 100644 " + strings.Repeat("c", 40) + " " + strings.Repeat("d", 40) + " M"
	for _, tc := range []struct {
		name, frame string
	}{
		{"missing header", "\n"},
		{"wrong pair", otherPair + "\n"},
		{"partial header", pair[:len(pair)-1]},
		{"partial metadata", pair + ":" + meta},
		{"partial filename", pair + ":" + meta + "\x00file"},
		{"missing completion", pair + ":" + meta + "\x00file\x00"},
		{"empty filename", pair + ":" + meta + "\x00\x00\n"},
		{"bad object", pair + ":100644 100644 bad bad M\x00file\x00\n"},
		{"rename status", pair + ":" + strings.TrimSuffix(meta, "M") + "R100\x00old\x00new\x00\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := readDiffTreeFrame(bufio.NewReader(strings.NewReader(tc.frame)), pair); err == nil {
				t.Fatalf("accepted malformed frame %q", tc.frame)
			}
		})
	}
}

func TestExactDiffFramesKeepEmptyAndNulDelimitedPaths(t *testing.T) {
	t.Parallel()
	for _, size := range []int{40, 64} {
		pair := strings.Repeat("a", size) + " " + strings.Repeat("b", size) + "\n"
		meta := ":100644 100644 " + strings.Repeat("c", size) + " " + strings.Repeat("d", size) + " M\x00"
		var frames strings.Builder
		frames.WriteString(pair + "\n" + pair)
		names := []string{"\n", "line\nname", "tab\tname", ":header", "quote\"name", "back\\slash"}
		for _, name := range names {
			frames.WriteString(meta + name + "\x00")
		}
		frames.WriteString("\n")
		reader := bufio.NewReader(strings.NewReader(frames.String()))
		if entries, err := readDiffTreeFrame(reader, pair); err != nil || len(entries) != 0 {
			t.Fatalf("%d-digit empty frame = %+v, %v", size, entries, err)
		}
		entries, err := readDiffTreeFrame(reader, pair)
		if err != nil || len(entries) != len(names) {
			t.Fatalf("%d-digit filename frame = %+v, %v", size, entries, err)
		}
		for i, name := range names {
			if entries[i].path != name || entries[i].status != 'M' || entries[i].oldMode != "100644" || entries[i].newMode != "100644" {
				t.Errorf("%d-digit entry %d = %+v, want unchanged filename %q and modification", size, i, entries[i], name)
			}
		}
	}
}
