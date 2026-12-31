//go:build testhooks

package documents_test

import (
	"bufio"
	"errors"
	"mime/multipart"
	"net/textproto"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
)

func TestArtifactMultipartHeaderKeepsFirstValue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		input string
		key   string
		want  string
	}{
		{
			name:  "empty first value",
			input: "content-transfer-encoding:\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n",
			key:   "Content-Transfer-Encoding",
			want:  "",
		},
		{
			name:  "nonempty first value",
			input: "content-disposition: form-data; name=actor\r\nCONTENT-DISPOSITION: attachment\r\n\r\n",
			key:   "Content-Disposition",
			want:  "form-data; name=actor",
		},
		{
			name:  "folded first value",
			input: "Content-Type: text/plain;\r\n\tcharset=utf-8\r\ncontent-type: application/json\r\n\r\n",
			key:   "Content-Type",
			want:  "text/plain; charset=utf-8",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			header, _, err := documents.ReadArtifactMultipartHeaderForTest(bufio.NewReader(strings.NewReader(row.input)), 4096, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := header.Get(row.key); got != row.want {
				t.Fatalf("first value = %q, want %q", got, row.want)
			}
			if values := header[row.key]; len(values) != 1 {
				t.Fatalf("retained values = %q, want one value", values)
			}
		})
	}
}

func TestArtifactMultipartHeaderRejectsInvalidDuplicate(t *testing.T) {
	t.Parallel()
	for _, input := range []string{
		"X: first\r\nx: invalid\x00value\r\n\r\n",
		"X: first\r\nx: second\r\n\tinvalid\x7fvalue\r\n\r\n",
	} {
		_, _, err := documents.ReadArtifactMultipartHeaderForTest(bufio.NewReader(strings.NewReader(input)), 4096, nil)
		var protocolError textproto.ProtocolError
		if !errors.As(err, &protocolError) {
			t.Fatalf("invalid duplicate error = %v, want textproto.ProtocolError", err)
		}
	}
}

func TestArtifactMultipartHeaderAccountsForDiscardedDuplicateValues(t *testing.T) {
	t.Parallel()
	input := strings.Repeat("X: "+strings.Repeat("v", 32)+"\r\n", 16) + "\r\n"
	for _, row := range []struct {
		name    string
		memory  int64
		wantErr error
	}{
		{name: "within bound", memory: 1024},
		{name: "over bound", memory: 512, wantErr: multipart.ErrMessageTooLarge},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, _, err := documents.ReadArtifactMultipartHeaderForTest(bufio.NewReader(strings.NewReader(input)), row.memory, nil)
			if !errors.Is(err, row.wantErr) {
				t.Fatalf("header error = %v, want %v", err, row.wantErr)
			}
		})
	}
}

func TestArtifactMultipartHeaderBoundsRetainedEmptyDuplicates(t *testing.T) {
	t.Parallel()
	input := strings.Repeat("x:\r\nX:\r\n", 10000) + "\r\n"
	header, _, err := documents.ReadArtifactMultipartHeaderForTest(bufio.NewReader(strings.NewReader(input)), 1024, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(header) != 1 {
		t.Fatalf("retained header keys = %d, want 1", len(header))
	}
	values := header["X"]
	if len(values) != 1 || cap(values) != 1 {
		t.Fatalf("retained values length = %d, capacity = %d, want 1 each", len(values), cap(values))
	}
	if values[0] != "" {
		t.Fatalf("first value = %q, want empty", values[0])
	}
}
