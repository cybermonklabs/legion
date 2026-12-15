package cifold

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
)

// The replay reads the head's state as the evidence bucket stores it, not through the store's own
// code: the store keeps no source payload in memory (internal/cistore/evidence.go, evidenceValue)
// and exports no reader of a head's evidence, so the stored values are what Go holds. Their form is
// internal/cistore/evidence_value.go's frame and the JSON of evidenceValue, expiredReceipt and
// sentValue (evidence.go, evidence_expiry.go, evidence_head.go); a change of that form fails this
// read, never a comparison in silence.

// sourceFormat is the first byte of a source series' stored value (evidence_value.go): then the
// lengths of its record, its kept revision's text and its sending state, each four bytes
// big-endian, then those parts and the current revision's first-send text.
const (
	sourceFormat      = 2
	sourceHeaderBytes = 1 + 3*4
)

// The kinds a source key's record names: a source series, or its expiry receipt.
const (
	sourceKind  = "ci-source"
	receiptKind = "ci-expired"
)

// storedRange is a revision's inclusive range of record sequences (owedRange).
type storedRange struct {
	LowestSeq uint64 `json:"lowest_seq"`
	Seq       uint64 `json:"seq"`
}

// storedGuard is a series' guard record of one run (runGuard): the version that seeded it, and the
// boundary of the read that cleared it, 0 while it is live.
type storedGuard struct {
	Seq     uint64 `json:"seq"`
	Covered uint64 `json:"covered"`
}

// storedSource is the JSON of a source key's record part: a source series (evidenceValue) or, where
// its kind is receiptKind, the receipt its expiry wrote (expiredReceipt), the fields the replay
// reads of each.
type storedSource struct {
	Kind        string                         `json:"kind"`
	Series      string                         `json:"series"`
	Seq         uint64                         `json:"seq"`
	LowestSeq   uint64                         `json:"lowest_seq"`
	FirstSeq    uint64                         `json:"first_seq"`
	Complete    bool                           `json:"complete"`
	Record      cievidence.Record              `json:"record"`
	Read        *cievidence.ReadPoint          `json:"read"`
	EqualReads  map[int64]cievidence.ReadPoint `json:"equal_reads"`
	AskReason   string                         `json:"ask_reason"`
	AnswersRead bool                           `json:"answers_read"`
	Unreadable  string                         `json:"unreadable"`
	Guards      map[int64]storedGuard          `json:"guards"`
	LowerBounds map[int64]uint64               `json:"lower_bounds"`
	LastFull    map[int64]cievidence.CheckRun  `json:"last_full"`
	Kept        *storedRange                   `json:"kept"`
	// BridgedPulls and CarriedConflicts are the series' bridged pull requests and the carried
	// concluded values it took as second completions (evidenceValue).
	BridgedPulls     []string          `json:"bridged_pulls"`
	CarriedConflicts []storedConcluded `json:"carried_conflicts"`
}

// storedConcluded is one carried conflict a series keeps: a run id and its exact conclusion.
type storedConcluded struct {
	ID         int64  `json:"id"`
	Conclusion string `json:"conclusion"`
}

// storedSent is a head's sending state (sentValue), at its key or carried in a source series.
type storedSent struct {
	Series  string       `json:"series"`
	Sending *storedRange `json:"sending"`
	Acked   uint64       `json:"acked"`
}

// storedHead is one read of a head's state: its newest source key's value, the kept revision's
// text and the current revision's first-send text as stored (each a revision's compressed text,
// which cievidence.DecodeRevision reads), the head's newest sending state, the pull requests the
// live series' written key holds, and the stream sequence of the head's newest message of any key.
type storedHead struct {
	found    bool
	source   storedSource
	keptText []byte
	sentText []byte
	sent     storedSent
	written  []string
	frontier uint64
}

// present reports whether the head holds a live source series: an evidence record.
func (h storedHead) present() bool { return h.found && h.source.Kind == sourceKind }

// seq is the head's sequence: that of its newest change, which its series' receipt keeps, 0 for a
// head with no change.
func (h storedHead) seq() uint64 {
	if !h.found {
		return 0
	}
	return h.source.Seq
}

// acked is the sequence of the series' newest acknowledged revision.
func (h storedHead) acked() uint64 {
	if h.sent.Series == h.source.Series {
		return h.sent.Acked
	}
	return 0
}

// owed is each revision the head owes, the kept one first (headSnapshot.owed).
func (h storedHead) owed() []storedRange {
	if !h.present() {
		return nil
	}
	var owed []storedRange
	acked := h.acked()
	if h.source.Kept != nil && h.source.Kept.Seq > acked {
		owed = append(owed, *h.source.Kept)
	}
	if h.source.Seq > acked {
		owed = append(owed, storedRange{h.source.LowestSeq, h.source.Seq})
	}
	return owed
}

// run is the record's run id, nil where it holds none.
func (h storedHead) run(id int64) *cievidence.CheckRun {
	i := slices.IndexFunc(h.source.Record.CheckRuns, func(run cievidence.CheckRun) bool { return run.ID == id })
	if i < 0 {
		return nil
	}
	return &h.source.Record.CheckRuns[i]
}

// revisionText is the runs and the sequence of the revision of range r the head owes: the kept
// slot's frozen text; the current revision's first-send text where that send began, which the
// store encoded once and each send publishes; else the record as the store's encoder writes it at
// that send (evidenceValue.revisionRecord): each run whole but a held one, which a revision carries
// as its last full row where it has one and leaves out otherwise.
func (h storedHead) revisionText(r storedRange) ([]cievidence.CheckRun, uint64, error) {
	text := h.sentText
	if h.source.Kept != nil && *h.source.Kept == r {
		text = h.keptText
	}
	if len(text) > 0 {
		revision, err := cievidence.DecodeRevision(cievidence.HeadSubject(replayHead), text)
		if err != nil {
			return nil, 0, fmt.Errorf("the stored text of the revision %d: %w", r.Seq, err)
		}
		return revision.Record.CheckRuns, revision.Seq, nil
	}
	var runs []cievidence.CheckRun
	for _, run := range h.source.Record.CheckRuns {
		if !run.Held {
			runs = append(runs, run)
		} else if full, ok := h.source.LastFull[run.ID]; ok {
			runs = append(runs, full)
		}
	}
	return runs, h.source.Seq, nil
}

// headPrefix is the subject prefix of every key of head's state in the evidence bucket's stream.
func headPrefix(head cievidence.Head) string {
	return "$KV." + cievidence.EvidenceBucketName + ".head." + cievidence.Segment(head.Owner) + "." +
		cievidence.Segment(head.Repo) + "." + cievidence.Segment(head.SHA) + "."
}

// readStoredHead reads head's state from the evidence bucket's backing stream on conn: its newest
// source key and its sending key, each by its subject's last message, as the head fence reads them
// (headSnapshot.settle: the sending state a source series carries is the newest where the series
// was stored after the sending key), and the stream sequence of its newest message of any key.
func readStoredHead(ctx context.Context, conn *nats.Conn, head cievidence.Head) (storedHead, error) {
	prefix := headPrefix(head)
	var h storedHead
	front, ok, err := lastMessage(ctx, conn, prefix+">")
	if err != nil {
		return h, err
	}
	if ok {
		h.frontier = front.Sequence
	}
	source, ok, err := lastMessage(ctx, conn, prefix+"src.>")
	if err != nil || !ok {
		return h, err
	}
	h.found = true
	carried, err := h.decodeSource(source.Data)
	if err != nil {
		return h, fmt.Errorf("decode the head's source key %s: %w", source.Subject, err)
	}
	sent, ok, err := lastMessage(ctx, conn, prefix+"sent")
	if err != nil {
		return h, err
	}
	if ok {
		if err := json.Unmarshal(sent.Data, &h.sent); err != nil {
			return h, fmt.Errorf("decode the head's sending key: %w", err)
		}
	}
	if carried != nil && source.Sequence > sent.Sequence {
		h.sent = *carried
	}
	if !h.present() {
		return h, nil
	}
	written, ok, err := lastMessage(ctx, conn, prefix+"written."+h.source.Series)
	if err != nil {
		return h, err
	}
	if ok && len(written.Data) > 0 {
		if err := json.Unmarshal(written.Data, &h.written); err != nil {
			return h, fmt.Errorf("decode the series' written key %s: %w", written.Subject, err)
		}
	}
	return h, nil
}

// decodeSource reads a source key's stored value into h, and answers the sending state it
// carries, nil for none.
func (h *storedHead) decodeSource(data []byte) (*storedSent, error) {
	if len(data) < sourceHeaderBytes || data[0] != sourceFormat {
		return nil, errors.New("no source series' frame")
	}
	body := data[sourceHeaderBytes:]
	r, k, s := binary.BigEndian.Uint32(data[1:]), binary.BigEndian.Uint32(data[5:]), binary.BigEndian.Uint32(data[9:])
	if uint64(r)+uint64(k)+uint64(s) > uint64(len(body)) {
		return nil, fmt.Errorf("its parts of %d, %d and %d bytes run past its %d", r, k, s, len(body))
	}
	record, err := inflate(body[:r])
	if err != nil {
		return nil, fmt.Errorf("its record: %w", err)
	}
	if err := json.Unmarshal(record, &h.source); err != nil {
		return nil, fmt.Errorf("its record: %w", err)
	}
	if h.source.Kind != sourceKind && h.source.Kind != receiptKind {
		return nil, fmt.Errorf("its record is of kind %q", h.source.Kind)
	}
	h.keptText = body[r : r+k]
	h.sentText = body[r+k+s:]
	if s == 0 {
		return nil, nil
	}
	sending, err := inflate(body[r+k : r+k+s])
	if err != nil {
		return nil, fmt.Errorf("its sending state: %w", err)
	}
	var carried storedSent
	if err := json.Unmarshal(sending, &carried); err != nil {
		return nil, fmt.Errorf("its sending state: %w", err)
	}
	return &carried, nil
}

func inflate(data []byte) ([]byte, error) {
	return io.ReadAll(flate.NewReader(bytes.NewReader(data)))
}

// streamMessage is a message of the evidence bucket's stream as STREAM.MSG.GET answers it.
type streamMessage struct {
	Subject  string `json:"subject"`
	Sequence uint64 `json:"seq"`
	Data     []byte `json:"data"`
}

// lastMessage is the last message of the evidence bucket's stream on filter, a subject or a subject
// pattern, and false where it holds none. It sends STREAM.MSG.GET itself, as the store does
// (Store.lastOnLeader): jetstream.Stream.GetLastMsgForSubject takes a direct get on a bucket's
// stream, whose request subject cannot carry a pattern.
func lastMessage(ctx context.Context, conn *nats.Conn, filter string) (streamMessage, bool, error) {
	body, err := json.Marshal(struct {
		LastFor string `json:"last_by_subj"`
	}{filter})
	if err != nil {
		return streamMessage{}, false, err
	}
	msg, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET.KV_"+cievidence.EvidenceBucketName, body)
	if err != nil {
		return streamMessage{}, false, fmt.Errorf("read the last message of %s: %w", filter, err)
	}
	var response struct {
		Error   *jetstream.APIError `json:"error"`
		Message *streamMessage      `json:"message"`
	}
	if err := json.Unmarshal(msg.Data, &response); err != nil {
		return streamMessage{}, false, fmt.Errorf("decode the last message of %s: %w", filter, err)
	}
	switch {
	case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
		return streamMessage{}, false, nil
	case response.Error != nil:
		return streamMessage{}, false, fmt.Errorf("read the last message of %s: %w", filter, response.Error)
	case response.Message == nil:
		return streamMessage{}, false, fmt.Errorf("read the last message of %s: no message in the answer", filter)
	}
	return *response.Message, true, nil
}
