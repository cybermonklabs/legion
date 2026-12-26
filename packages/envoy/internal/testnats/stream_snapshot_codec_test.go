package testnats

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestStreamSnapshotCodecPreservesEveryByte(t *testing.T) {
	want := StreamSnapshot{
		config: []byte(" {\n\t\"name\": \"S\", \"unknown\": [ 1, 2 ] } "),
		state:  []byte("\n{ \"messages\": 1, \"future\": {\"x\":true} }\t"),
		chunks: [][]byte{{0, 255, '\r', '\n'}, []byte("second\x00chunk")},
	}
	var encoded bytes.Buffer
	if err := WriteStreamSnapshot(&encoded, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadStreamSnapshot(&encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded snapshot = %#v; want %#v", got, want)
	}
}

func TestStreamSnapshotCodecRejectsInvalidEnvelopes(t *testing.T) {
	for _, raw := range []string{
		``, `{`, `null`, `{}`, `{"version":2,"config":"e30=","state":"e30=","chunks":[]}`,
		`{"version":1,"config":"e30=","state":"e30="}`,
		`{"version":1,"config":"!","state":"e30=","chunks":[]}`,
		`{"version":1,"config":"e30=","state":"e30=","chunks":null}`,
		`{"version":1,"config":"e30=","state":"e30=","chunks":[]} {}`,
		`{"version":1,"config":"e30=","state":"e30=","chunks":[],"extra":1}`,
		`{"version":1,"config":"e30=","state":"e30=","chunks":[""]}`,
		`{"version":1,"config":"e30=","state":"e30=","chunks":[null]}`,
	} {
		t.Run(raw, func(t *testing.T) {
			if _, err := ReadStreamSnapshot(strings.NewReader(raw)); err == nil {
				t.Fatalf("accepted invalid envelope %q", raw)
			}
		})
	}
}

type snapshotCodecBrokenWriter struct{}

func (snapshotCodecBrokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestStreamSnapshotCodecReturnsWriteErrors(t *testing.T) {
	err := WriteStreamSnapshot(snapshotCodecBrokenWriter{}, StreamSnapshot{config: []byte("{}"), state: []byte("{}")})
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write error = %v; want closed pipe", err)
	}
}

func TestStreamSnapshotCodecRefusesToWriteAnEmptyChunk(t *testing.T) {
	for _, chunks := range [][][]byte{
		{nil, []byte("archive")},
		{[]byte("archive"), {}, []byte("later")},
	} {
		var encoded bytes.Buffer
		if err := WriteStreamSnapshot(&encoded, StreamSnapshot{config: []byte("{}"), state: []byte("{}"), chunks: chunks}); err == nil {
			t.Fatal("wrote an empty chunk that a restore would read as the end of the data")
		}
		if encoded.Len() != 0 {
			t.Fatalf("wrote %d bytes for a refused snapshot", encoded.Len())
		}
	}
}
