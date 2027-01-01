package pace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
)

var stagedFrom = time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

func stagedDay(t *testing.T, sessions []string, records ...fanouttest.ReplayRecord) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "replay.zst")
	writeStagedDay(t, path, sessions, records...)
	return path
}

func writeStagedDay(t *testing.T, path string, sessions []string, records ...fanouttest.ReplayRecord) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := zstd.NewWriter(file)
	if err != nil {
		t.Fatal(err)
	}
	end := fanouttest.ReplayEnd{}
	for _, r := range records {
		if r.List != nil {
			end.Lists++
			continue
		}
		end.Messages++
		end.Copies += int64(len(r.Message.To))
	}
	all := append([]fanouttest.ReplayRecord{{Header: &fanouttest.ReplayHeader{Form: fanouttest.ReplayForm, From: stagedFrom, To: stagedFrom.Add(24 * time.Hour), LogFirstSeq: 7, LogEndSeq: 8, Sessions: sessions}}}, records...)
	encoder := json.NewEncoder(packed)
	for _, r := range append(all, fanouttest.ReplayRecord{End: &end}) {
		if err := encoder.Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
