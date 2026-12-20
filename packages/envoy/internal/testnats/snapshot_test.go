//go:build unix

package testnats

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSnapshotDownloadAcceptsBothEOFFormsAndRejectsErrorStatuses(t *testing.T) {
	for _, status := range []string{"", "204", "408", "500"} {
		t.Run("status-"+status, func(t *testing.T) {
			_, uri := StartConfig(t, "", nil, true)
			conn, err := natsgo.Connect(uri)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_, err = conn.Subscribe("$JS.API.STREAM.SNAPSHOT.fixture", func(request *natsgo.Msg) {
				var input struct {
					Subject string `json:"deliver_subject"`
				}
				if err := json.Unmarshal(request.Data, &input); err != nil {
					return
				}
				_ = request.Respond([]byte(`{"config":{"name":"fixture"},"state":{"messages":1}}`))
				// A nonempty last chunk without Reply is data, not a terminal message.
				_ = conn.Publish(input.Subject, []byte("last partial chunk"))
				end := natsgo.NewMsg(input.Subject)
				if status != "" {
					end.Header.Set("Status", status)
				}
				_ = conn.PublishMsg(end)
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.Flush(); err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			snap, err := SnapshotStream(ctx, conn, "fixture")
			if status == "408" || status == "500" {
				if err == nil || !strings.Contains(err.Error(), status) {
					t.Fatalf("status %s: %v; want explicit failure", status, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(snap.chunks) != 1 || string(snap.chunks[0]) != "last partial chunk" {
				t.Fatalf("chunks = %q", snap.chunks)
			}
		})
	}
}

func TestRestoreRejectsExplicitChunkErrorsAndRequiresFinalStreamInfo(t *testing.T) {
	for _, row := range []struct {
		name, chunk, final string
		ok                 bool
	}{
		{"empty-ack", "", `{"config":{"name":"fixture"},"created":"2026-01-01T00:00:00Z","state":{"messages":1}}`, true},
		{"api-chunk-error", `{"error":{"code":500,"description":"storage failure"}}`, "", false},
		{"legacy-chunk-error", "-ERR 'storage failure during restore'", "", false},
		{"empty-final", "", "", false},
		{"missing-state", "", `{"config":{"name":"fixture"},"created":"2026-01-01T00:00:00Z"}`, false},
		{"missing-info", "", `{}`, false},
		{"api-final-error", "", `{"error":{"code":500,"description":"invalid archive"}}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, uri := StartConfig(t, "", nil, true)
			conn, err := natsgo.Connect(uri)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_, err = conn.Subscribe("fixture.upload", func(request *natsgo.Msg) {
				if len(request.Data) > 0 {
					_ = request.Respond([]byte(row.chunk))
				} else {
					_ = request.Respond([]byte(row.final))
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = conn.Subscribe("$JS.API.STREAM.RESTORE.fixture", func(request *natsgo.Msg) {
				_ = request.Respond([]byte(`{"deliver_subject":"fixture.upload"}`))
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.Flush(); err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			err = RestoreStream(ctx, conn, "fixture", StreamSnapshot{config: json.RawMessage(`{"name":"fixture"}`), state: json.RawMessage(`{}`), chunks: [][]byte{[]byte("archive")}})
			if (err == nil) != row.ok {
				t.Fatalf("restore error = %v; want success %v", err, row.ok)
			}
		})
	}
}

func TestSnapshotDirectoryPreservesARealArchiveAndRestoresIt(t *testing.T) {
	_, uri := Start(t)
	conn := Connect(t, uri)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "fixture", Subjects: []string{"fixture.data"}, Storage: natsgo.FileStorage}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := js.Publish("fixture.data", []byte(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	ctx := testwait.Context(t)
	snap, err := SnapshotStream(ctx, conn, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "snapshot")
	digest, err := snap.WriteDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	read, actual, err := ReadSnapshotDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if actual != digest || !bytes.Equal(bytes.Join(snap.chunks, nil), bytes.Join(read.chunks, nil)) || !bytes.Equal(snap.config, read.config) || !bytes.Equal(snap.state, read.state) {
		t.Fatal("saved snapshot changed")
	}
	_, other := Start(t)
	target := Connect(t, other)
	defer target.Close()
	if err := RestoreStream(ctx, target, "fixture", read); err != nil {
		t.Fatal(err)
	}
	restored, err := target.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := restored.StreamInfo("fixture")
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 3 || info.State.LastSeq != 3 {
		t.Fatalf("restored state = %+v", info.State)
	}
	for i := range uint64(3) {
		message, err := restored.GetMsg("fixture", i+1)
		if err != nil || string(message.Data) != fmt.Sprint(i) {
			t.Fatalf("message %d = %v, %v", i+1, message, err)
		}
	}
}
