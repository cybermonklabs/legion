package main

import (
	"bytes"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
)

// xs is a text of one letter, as long as one likes, without memory for it.
type xs struct{}

func (xs) Read(into []byte) (int, error) {
	for i := range into {
		into[i] = 'x'
	}
	return len(into), nil
}

// TestAnOutputOfAnyLengthTakesLittleMemory reads what a test prints in one line that is longer than a machine may have memory for.
func TestAnOutputOfAnyLengthTakesLittleMemory(t *testing.T) {
	const long = 512 << 20
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	var shown ends
	tests, verdict := read(io.MultiReader(strings.NewReader("\x16=== RUN   TestLoud\nfirst\n"), io.LimitReader(xs{}, long),
		strings.NewReader("\x16--- FAIL: TestLoud (0.00s)\n\x16FAIL\n")), &shown, func() {})
	runtime.ReadMemStats(&after)
	if got := tests["TestLoud"]; !got.failed || verdict != someFailed {
		t.Errorf("the test ended with %+v, and the program with %q", got, verdict)
	}
	said := shown.String()
	if !strings.HasPrefix(said, "=== RUN   TestLoud\nfirst\nxxx") || !strings.HasSuffix(said, "xxx--- FAIL: TestLoud (0.00s)\nFAIL\n") || !strings.Contains(said, "bytes that the tests printed are left out here") {
		t.Errorf("begin, gap or end is not there: %.60q ... %q", said, said[max(0, len(said)-60):])
	}
	if len(said) > 2*most+200 {
		t.Errorf("it holds %d bytes", len(said))
	}
	if grown := int64(after.Sys) - int64(before.Sys); grown > 64<<20 {
		t.Errorf("%d bytes of output took %d bytes of memory", long, grown)
	}
}

// TestALongLineIsReadAsAShortOne puts the words of the testing package, and bytes that a test logs, at each place where read can part a line.
func TestALongLineIsReadAsAShortOne(t *testing.T) {
	parted := 0
	for _, near := range []int{64 << 10, longest - 64<<10, longest, longest + 64<<10} {
		for at := near - 4; at <= near+4; at++ {
			for _, one := range []struct{ text, word string }{
				{"\x16--- PASS: TestA (0.00s)", "pass"},
				{"\x1b\x16--- PASS: TestA (0.00s)", ""},
				{"\x1b\x1b\x16--- PASS: TestA (0.00s)", "pass"},
				{"\x1b\x1b\x1b\x16--- PASS: TestA (0.00s)", ""},
				{"\x1b", ""},
				{"\x0fan error\x0e", ""},
			} {
				line := strings.Repeat("x", at) + one.text
				if !strings.Contains(one.text, "PASS") {
					line += strings.Repeat("y", 2*longest)
				}
				var got bytes.Buffer
				tests, _ := read(strings.NewReader(line+"\nlast\n"), &got, func() {})
				want, _ := unmarked(line)
				if got.String() != want+"\nlast\n" {
					t.Fatalf("%q after %d bytes: what is shown is another text", one.text, at)
				}
				if tests["TestA"].word != one.word {
					t.Errorf("%q after %d bytes: the word is %q, want %q", one.text, at, tests["TestA"].word, one.word)
				}
				if len(line) > longest {
					parted++
				}
			}
		}
	}
	if parted == 0 {
		t.Error("no line was long enough to be parted")
	}
}

// TestEndsHoldsAllOfAShortText writes texts of each length around the limits, in pieces of each kind.
func TestEndsHoldsAllOfAShortText(t *testing.T) {
	for _, size := range []int{0, 1, most - 1, most, most + 1, 2*most - 1, 2 * most, 2*most + 1, 5 * most} {
		text := make([]byte, size)
		for i := range text {
			text[i] = byte('a' + i/97%26)
		}
		for _, piece := range []int{1000, 64 << 10, 3 * most} {
			var e ends
			for rest := text; len(rest) > 0; rest = rest[min(piece, len(rest)):] {
				if n, err := e.Write(rest[:min(piece, len(rest))]); n != min(piece, len(rest)) || err != nil {
					t.Fatalf("it wrote %d: %v", n, err)
				}
			}
			want := string(text)
			if size > 2*most {
				want = fmt.Sprintf("%s\n... %d bytes that the tests printed are left out here ...\n%s", text[:most], size-2*most, text[size-most:])
			}
			if e.String() != want {
				t.Errorf("a text of %d bytes in pieces of %d is another one", size, piece)
			}
		}
	}
}
