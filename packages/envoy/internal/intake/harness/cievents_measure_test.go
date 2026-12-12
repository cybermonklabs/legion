//go:build intake_harness && unix

package harness

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/cilane"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/envoyload"
)

// ciMeasureSinkBytes is the measurement's own sink: large enough to hold one publication of every
// GitHub delivery of the corpus, so no publication of the measurement is refused. It is the
// measurement's input alone, never a native run's selected limit.
const ciMeasureSinkBytes = 1 << 30

// ciShape is the measured stored size of the CI-lane publications of one delivery kind.
type ciShape struct {
	Event            string `json:"event"`
	Action           string `json:"action"`
	Deliveries       int    `json:"deliveries_sent"`
	Publications     int    `json:"publications"`
	MinStoredBytes   uint64 `json:"min_stored_bytes"`
	MaxStoredBytes   uint64 `json:"max_stored_bytes"`
	TotalStoredBytes uint64 `json:"total_stored_bytes"`
	MaxSubjectBytes  int    `json:"max_subject_bytes"`
	MaxHeaderBytes   int    `json:"max_header_bytes"`
	MaxPayloadBytes  int    `json:"max_payload_bytes"`
}

// TestIntakeCIEventsStoredBytes measures the stored bytes NATS accounts for each actual CI-lane
// publication shape, on the NATS version the launcher builds: the verified corpus's every GitHub
// delivery at the mix, its two minute templates and its failing-lane volume bodies go once each
// through the real receiver and processor, and each message ENVOY_CI_EVENTS then holds is read raw,
// its subject, headers (the message id among them) and payload, and sized by the file store's
// accounting of that version. The sum must equal the stream's own stored bytes, which proves the
// accounting on this server. The result is the per-kind input of each native run's derived
// CI-sink limit; this test selects no run's limit.
func TestIntakeCIEventsStoredBytes(t *testing.T) {
	// Not parallel: it starts a complete multi-process stack.
	run := os.Getenv("RUN")
	if run == "" {
		t.Fatal("RUN names the directory the measurement writes to")
	}
	verdict := NewVerdict("ci-sink-measurement")
	t.Cleanup(func() { verdict.Write(t, filepath.Join(run, "verdict-ci-sink-measurement.json")) })
	corpus := tenfoldLoadCorpus(t, t.TempDir())
	raw, err := os.ReadFile(filepath.Join(corpus.ViewDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var view envoyload.CorpusManifest
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	stack := Start(t, Options{Dir: filepath.Join(run, "measure-stack"), CIEventsMaxBytes: ciMeasureSinkBytes})
	stack.RecordBinaries(t, verdict)
	version, err := exec.Command(stack.Binaries["nats-server"], "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("read the NATS server's version: %v", err)
	}

	type sent struct{ event, action string }
	sends := map[string]sent{}
	refused := 0
	n := 0
	send := func(event, action string, body []byte) {
		n++
		id := fmt.Sprintf("%08x-0000-4000-8000-%012x", 0xc1a5, n)
		sends[id] = sent{event, action}
		if status := stack.SendGitHub(t, id, event, body); status/100 != 2 {
			refused++
		}
	}
	for _, d := range view.Deliveries {
		body, err := os.ReadFile(filepath.Join(corpus.ViewDir, filepath.FromSlash(d.BodyFile)))
		if err != nil {
			t.Fatal(err)
		}
		event := d.Event
		if event == "" {
			event = d.Headers["X-GitHub-Event"]
		}
		send(event, d.Action, body)
	}
	for _, body := range append(append([]tenfoldBody(nil), corpus.Templates...), corpus.Volume...) {
		send(body.Line.Event, body.Line.Action, body.Bytes)
	}
	verdict.Assert(t, "every-measurement-delivery-answered-2xx", refused == 0, map[string]any{"sent": len(sends), "not_2xx": refused})

	// The processor has finished once its delivery durables hold nothing and the CI stream stops
	// growing.
	_, js := stack.Provisioning(t)
	var last uint64
	stableSince := time.Now()
	drained := testwait.Holds(waitBound(t, 30*time.Minute), time.Second, func() bool {
		for _, durable := range []string{bus.IntakeGitHubDurable, bus.IntakeCIPendingDurable} {
			stream := bus.IntakeDeliveriesStream
			if durable == bus.IntakeCIPendingDurable {
				stream = bus.IntakeCIPendingStream
			}
			info, err := js.ConsumerInfo(stream, durable)
			if err != nil || info.NumPending != 0 || info.NumAckPending != 0 {
				stableSince = time.Now()
				return false
			}
		}
		info, err := js.StreamInfo(bus.CIEventsStream)
		if err != nil {
			return false
		}
		if info.State.LastSeq != last {
			last, stableSince = info.State.LastSeq, time.Now()
			return false
		}
		return time.Since(stableSince) >= 10*time.Second
	})
	verdict.Assert(t, "processor-drained", drained, map[string]any{"ci_events_last_seq": last})

	nc, _ := stack.Provisioning(t)
	info, err := js.StreamInfo(bus.CIEventsStream)
	if err != nil {
		t.Fatal(err)
	}
	shapes := map[string]*ciShape{}
	var accounted uint64
	unmapped := 0
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		subject, headers, data := ciRawMessage(t, nc, seq)
		stored := ciFileStoreSize(len(subject), len(headers), len(data))
		accounted += stored
		header, err := nats.DecodeHeadersMsg(headers)
		if err != nil {
			t.Fatalf("decode the headers of CI message %d: %v", seq, err)
		}
		origin, ok := sends[strings.TrimPrefix(header.Get(nats.MsgIdHdr), "github.")]
		if !ok {
			unmapped++
			continue
		}
		key := origin.event + "/" + origin.action
		shape := shapes[key]
		if shape == nil {
			shape = &ciShape{Event: origin.event, Action: origin.action, MinStoredBytes: stored}
			shapes[key] = shape
		}
		shape.Publications++
		shape.TotalStoredBytes += stored
		shape.MinStoredBytes = min(shape.MinStoredBytes, stored)
		shape.MaxStoredBytes = max(shape.MaxStoredBytes, stored)
		shape.MaxSubjectBytes = max(shape.MaxSubjectBytes, len(subject))
		shape.MaxHeaderBytes = max(shape.MaxHeaderBytes, len(headers))
		shape.MaxPayloadBytes = max(shape.MaxPayloadBytes, len(data))
	}
	kinds := map[string]bool{}
	for _, origin := range sends {
		key := origin.event + "/" + origin.action
		if shapes[key] == nil {
			shapes[key] = &ciShape{Event: origin.event, Action: origin.action}
		}
		shapes[key].Deliveries++
		kinds[origin.event] = cilane.IsKind(origin.event)
	}
	rows := make([]*ciShape, 0, len(shapes))
	for _, shape := range shapes {
		rows = append(rows, shape)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Event+rows[i].Action < rows[j].Event+rows[j].Action })
	verdict.Assert(t, "file-store-accounting-equals-stored-bytes", accounted == info.State.Bytes, map[string]any{
		"accounted_bytes": accounted, "stream_stored_bytes": info.State.Bytes, "messages": info.State.Msgs})
	verdict.Assert(t, "every-publication-mapped-to-its-delivery", unmapped == 0, map[string]any{"unmapped": unmapped})
	writeJSON(t, filepath.Join(run, "ci-events-measurement.json"), map[string]any{
		"nats_server_version":    strings.TrimSpace(string(version)),
		"corpus_manifest_sha256": corpus.ManifestSHA256, "corpus_name": corpus.Name,
		"formula":         "stored = 22 + subject + message (+ 4 + headers where headers are present) + 8: nats-server file store per-message accounting",
		"deliveries_sent": len(sends), "ci_kinds": kinds,
		"stream_stored_bytes": info.State.Bytes, "stream_messages": info.State.Msgs, "sink_max_bytes": ciMeasureSinkBytes,
		"publications_per_delivery_at_most": 1, "publication_message_id": "github.<X-GitHub-Delivery>",
		"shapes": rows,
	})
}

// ciRawMessage reads one stored message of ENVOY_CI_EVENTS as the server holds it: its subject,
// its raw header block and its payload.
func ciRawMessage(t testing.TB, nc *nats.Conn, seq uint64) (string, []byte, []byte) {
	t.Helper()
	request, _ := json.Marshal(map[string]uint64{"seq": seq})
	reply, err := nc.Request("$JS.API.STREAM.MSG.GET."+bus.CIEventsStream, request, 10*time.Second)
	if err != nil {
		t.Fatalf("get CI message %d: %v", seq, err)
	}
	var answer struct {
		Message *struct {
			Subject string `json:"subject"`
			Hdrs    string `json:"hdrs"`
			Data    string `json:"data"`
		} `json:"message"`
		Error *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Message == nil {
		t.Fatalf("read CI message %d: %v %s", seq, err, reply.Data)
	}
	headers, err := base64.StdEncoding.DecodeString(answer.Message.Hdrs)
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(answer.Message.Data)
	if err != nil {
		t.Fatal(err)
	}
	return answer.Message.Subject, headers, data
}

// ciFileStoreSize is the file store's accounting of one message (nats-server's
// fileStoreMsgSizeRaw), the size StreamInfo's stored bytes sums.
func ciFileStoreSize(subject, headers, data int) uint64 {
	if headers == 0 {
		return uint64(22 + subject + data + 8)
	}
	return uint64(22 + subject + 4 + headers + data + 8)
}
