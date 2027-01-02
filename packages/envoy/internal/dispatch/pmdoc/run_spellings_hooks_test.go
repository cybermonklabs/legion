//go:build testhooks

package pmdoc

import (
	"strings"
	"testing"
)

//nolint:paralleltest // it replaces the process-wide inline readBackObserver.
func TestRenderReadsEachWritingBackUnderAReaderOnce(t *testing.T) {
	const markdown = unreadableRun + "lorem ipsum\n"
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("Parse(%q) = %v", markdown, err)
	}
	type read struct {
		markdown string
		reader   inlineReader
	}
	reads := map[read]int{}
	readBackObserver = func(markdown string, reader inlineReader) { reads[read{markdown, reader}]++ }
	defer func() { readBackObserver = nil }()
	if _, err := Render(doc); err != nil {
		t.Fatalf("Render(Parse(%q)) = %v", markdown, err)
	}
	if len(reads) <= readBackReaderCount {
		t.Fatalf("Render(Parse(%q)) read back %d writings under a reader, want it to try its respellings", markdown, len(reads))
	}
	repeated, total := 0, 0
	for _, count := range reads {
		total += count
		if count > 1 {
			repeated++
		}
	}
	if repeated > 0 {
		t.Errorf("Render(Parse(%q)) made %d read-backs of %d writings under a reader, %d of them read more than once", markdown, total, len(reads), repeated)
	}
}

//nolint:paralleltest // it replaces the process-wide inline readBackObserver.
func TestALargeRunNoOneSpellingReadsBackIsReadBackAFewTimesItsLength(t *testing.T) {
	const unreadable = "p &#126;\\\\&#97;*&#126;* mail a@b.cc or see www.example.com "
	for name, ends := range map[string][2]string{
		"no spelling reads back":             {unreadable, "a*a*~*~*~\n"},
		"with U+FEFF before a mark":          {unreadable + "a&#65279;**!b** ", "a*a*~*~*~\n"},
		"only U+FEFF before a mark is wrong": {"xhttp: xwww. @ \\~ ", "a&#65279;**!b**\n"},
	} {
		t.Run(name, func(t *testing.T) {
			rendersALargeRunInAFewReadings(t, ends[0]+strings.Repeat("plain words ", 25000)+ends[1])
		})
	}
}

func rendersALargeRunInAFewReadings(t *testing.T, markdown string) {
	t.Helper()
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	readBackObserver = func(markdown string, _ inlineReader) { read += len(markdown) }
	defer func() { readBackObserver = nil }()
	rendered, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("a run of %d bytes rendered, reading back %d bytes", len(rendered), read)
	if limit := 6 * len(rendered); read > limit {
		t.Errorf("rendering %d bytes read back %d bytes, want at most %d", len(rendered), read, limit)
	}
	if reading, refused, err := storedMisread(doc, rendered, nil); reading.misread().reason != "" || refused != nil || err != nil {
		t.Errorf("the rendering reads back otherwise: %q, %v, %v", reading.misread().reason, refused, err)
	}
}
