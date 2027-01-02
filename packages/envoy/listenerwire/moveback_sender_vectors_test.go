package listenerwire_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type headerBlockRow struct {
	Name    string                    `json:"name"`
	Allowed []string                  `json:"allowed"`
	Block   string                    `json:"block"`
	Refused bool                      `json:"refused"`
	Header  map[string][]string       `json:"header"`
	Lines   []listenerwire.HeaderLine `json:"lines"`
}

type headerBlockVectors struct {
	Description string           `json:"description"`
	Sender      []headerBlockRow `json:"sender"`
	Rows        []headerBlockRow `json:"rows"`
}

func readHeaderBlockVectors(t testing.TB, name string) headerBlockVectors {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "headerblocks", name+".json"))
	if err != nil {
		t.Fatalf("read the %s vectors: %v", name, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var vectors headerBlockVectors
	if err := decoder.Decode(&vectors); err != nil {
		t.Fatalf("decode the %s vectors: %v", name, err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		t.Fatalf("after the JSON value in the %s vectors: got %v, want EOF", name, err)
	}
	return vectors
}

func requireBothAnswers(t *testing.T, section string, rows []headerBlockRow) {
	t.Helper()
	accepted, refused := 0, 0
	for _, row := range rows {
		if row.Refused {
			refused++
		} else {
			accepted++
		}
	}
	if accepted == 0 || refused == 0 {
		t.Fatalf("the %s vectors hold %d accepted and %d refused rows, want at least one of each", section, accepted, refused)
	}
}

func receivedHeader(t *testing.T, row headerBlockRow) (map[string][]string, int) {
	t.Helper()
	if row.Block == "" {
		return nil, 0
	}
	h, err := natsgo.DecodeHeadersMsg([]byte(row.Block))
	if err != nil {
		t.Fatalf("%s: nats.go refuses the block %q: %v", row.Name, row.Block, err)
	}
	return h, len(row.Block)
}

func TestCheckMoveBackSenderVectors(t *testing.T) {
	t.Parallel()
	rows := readHeaderBlockVectors(t, "MoveBackSender").Sender
	requireBothAnswers(t, "MoveBackSender sender", rows)
	for _, row := range rows {
		h, rawHeaderLen := receivedHeader(t, row)
		err := listenerwire.CheckMoveBackSender(h, rawHeaderLen)
		if (err != nil) != row.Refused {
			t.Errorf("%s: CheckMoveBackSender(%q, %d) = %v, want refused %t", row.Name, h, rawHeaderLen, err, row.Refused)
		}
	}
}
