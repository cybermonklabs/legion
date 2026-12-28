package listenerwire_test

import (
	"bytes"
	"maps"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

var markReaderHeaders = []string{"Nats-Msg-Id"}

func TestParseStoredHeaderBlockVectors(t *testing.T) {
	t.Parallel()
	rows := readHeaderBlockVectors(t, "StoredBlock").Rows
	requireBothAnswers(t, "StoredBlock", rows)
	for _, row := range rows {
		lines, err := listenerwire.ParseStoredHeaderBlock([]byte(row.Block))
		if (err != nil) != row.Refused {
			t.Errorf("%s: ParseStoredHeaderBlock(%q) = %q, %v; want refused %t", row.Name, row.Block, lines, err, row.Refused)
			continue
		}
		if !row.Refused && !slices.Equal(lines, row.Lines) {
			t.Errorf("%s: ParseStoredHeaderBlock(%q) reads %q, want %q", row.Name, row.Block, lines, row.Lines)
		}
	}
}

func TestCheckStoredHeaderBlockVectors(t *testing.T) {
	t.Parallel()
	rows := readHeaderBlockVectors(t, "MarkSource").Rows
	requireBothAnswers(t, "MarkSource", rows)
	for _, row := range rows {
		allowed := markReaderHeaders
		if row.Allowed != nil {
			allowed = row.Allowed
		}
		header, err := listenerwire.CheckStoredHeaderBlock([]byte(row.Block), allowed)
		if (err != nil) != row.Refused {
			t.Errorf("%s: CheckStoredHeaderBlock(%q) = %q, %v; want refused %t", row.Name, row.Block, header, err, row.Refused)
			continue
		}
		if !row.Refused && !maps.EqualFunc(header, row.Header, slices.Equal) {
			t.Errorf("%s: CheckStoredHeaderBlock(%q) answers %q, want %q", row.Name, row.Block, header, row.Header)
		}
	}
}

func TestCheckOwnerEndKeyVectors(t *testing.T) {
	t.Parallel()
	rows := readHeaderBlockVectors(t, "OwnerEndKey").Rows
	requireBothAnswers(t, "OwnerEndKey", rows)
	for _, row := range rows {
		if err := listenerwire.CheckOwnerEndKey([]byte(row.Block)); (err != nil) != row.Refused {
			t.Errorf("%s: CheckOwnerEndKey(%q) = %v, want refused %t", row.Name, row.Block, err, row.Refused)
		}
	}
}

func TestCheckOperatorEndKeyVectors(t *testing.T) {
	t.Parallel()
	rows := readHeaderBlockVectors(t, "OperatorEndKey").Rows
	requireBothAnswers(t, "OperatorEndKey", rows)
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			if err := listenerwire.CheckOperatorEndKey([]byte(row.Block)); (err != nil) != row.Refused {
				t.Errorf("CheckOperatorEndKey(%q) = %v, want refused %t", row.Block, err, row.Refused)
			}
		})
	}
}

func writtenCanonically(lines []listenerwire.HeaderLine) []byte {
	block := []byte("NATS/1.0\r\n")
	for _, line := range lines {
		block = append(block, line.Key+": "+line.Value+"\r\n"...)
	}
	return append(block, "\r\n"...)
}

func FuzzStoredHeaderBlock(f *testing.F) {
	for _, name := range []string{"StoredBlock", "MarkSource", "OwnerEndKey", "OperatorEndKey", "MoveBackSender"} {
		vectors := readHeaderBlockVectors(f, name)
		for _, rows := range [][]headerBlockRow{vectors.Rows, vectors.Sender} {
			for _, row := range rows {
				f.Add([]byte(row.Block))
			}
		}
	}
	f.Fuzz(func(t *testing.T, block []byte) {
		lines, err := listenerwire.ParseStoredHeaderBlock(block)
		header, checkErr := listenerwire.CheckStoredHeaderBlock(block, markReaderHeaders)
		ownerErr := listenerwire.CheckOwnerEndKey(block)
		operatorErr := listenerwire.CheckOperatorEndKey(block)
		if err != nil {
			if checkErr == nil || ownerErr == nil || operatorErr == nil {
				t.Fatalf("ParseStoredHeaderBlock refuses %q (%v), and the checks on it answer %v, %v, %v; want each refused", block, err, checkErr, ownerErr, operatorErr)
			}
			return
		}
		if len(block) == 0 {
			if len(lines) != 0 {
				t.Fatalf("ParseStoredHeaderBlock reads the empty block as %q, want no line", lines)
			}
			return
		}
		written := writtenCanonically(lines)
		if !bytes.Equal(written, block) {
			t.Fatalf("ParseStoredHeaderBlock accepts %q as %q, which written back canonically is %q", block, lines, written)
		}
		if again, err := listenerwire.ParseStoredHeaderBlock(written); err != nil || !slices.Equal(again, lines) {
			t.Fatalf("ParseStoredHeaderBlock reads %q, the lines of %q written back canonically, as %q, %v; want %q", written, block, again, err, lines)
		}
		if checkErr != nil {
			return
		}
		if len(header) != len(lines) {
			t.Fatalf("CheckStoredHeaderBlock answers %q for %q, whose lines are %q", header, block, lines)
		}
		for _, line := range lines {
			if !slices.Equal(header[line.Key], []string{line.Value}) {
				t.Fatalf("CheckStoredHeaderBlock answers %q for %q, whose lines are %q", header, block, lines)
			}
		}
	})
}
