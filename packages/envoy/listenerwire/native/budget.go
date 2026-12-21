package native

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"
)

// The byte budget of each stage a native message passes through, as functions of the source
// limit (ENVOY_NOTIFICATIONS' max_msg_size, the largest source it admits, header block and body
// together) and the context cap, which bounds a session copy's Envoy-Session-Contexts. The
// constants these read (FanoutCopyHeaderBaseBytes, RoleCopyHeaderMaxBytes,
// RepublishHeaderGrowthBytes, SessionServiceFrameHeaderBaseBytes, RoleServiceFrameHeaderMaxBytes,
// StoredReadPageMetadataMaxBytes) are computed in packages/contracts/src/envoy-native-frames.ts,
// whose doc comments give each derivation, and generated into this package;
// fixtures/envoy-native/budgets.json holds them and these functions' values for both languages.
// Every header block they bound stays under JetStreamHeaderMaxBytes for every admitted source and
// context cap, whatever that source's own header block holds, since no builder copies it. Each
// function refuses an input whose budget would pass JSONSequenceMax (checkBudget).

func checkSourceLimit(sourceLimit int64) error {
	if sourceLimit < 1 || sourceLimit > JSONSequenceMax {
		return fmt.Errorf("native: source limit %d is not a positive byte count", sourceLimit)
	}
	return nil
}

// checkBudget returns budget, the budget an input of value bytes gives, and refuses it past
// JSONSequenceMax (2^53 − 1): the TypeScript twins compute each budget as a JavaScript number,
// which past it no longer holds every whole number, so both languages refuse the input rather than
// answer apart. An input is at most JSONSequenceMax, so no budget here overflows an int64.
func checkBudget(budget int64, input string, value int64) (int64, error) {
	if budget > JSONSequenceMax {
		return 0, fmt.Errorf("native: %s %d gives a budget past %d bytes", input, value, int64(JSONSequenceMax))
	}
	return budget, nil
}

// MailboxMaxMsgSize is ENVOY_MAILBOXES' max_msg_size for the source limit and the context cap: a
// copy is its rebuilt header block, at most CopyHeaderMaxBytes(contextCap), and the source's body,
// which the source limit bounds. A source limit whose budget passes JSONSequenceMax is refused
// (checkBudget).
func MailboxMaxMsgSize(sourceLimit int64, contextCap int) (int64, error) {
	if err := checkSourceLimit(sourceLimit); err != nil {
		return 0, err
	}
	header, err := CopyHeaderMaxBytes(contextCap)
	if err != nil {
		return 0, err
	}
	return checkBudget(int64(header)+sourceLimit, "source limit", sourceLimit)
}

// RepublishedFrameMaxBytes is the largest message NATS republishes from ENVOY_MAILBOXES: a
// session copy at the mailbox limit and the five headers NATS adds, at most
// RepublishHeaderGrowthBytes. A source limit whose budget passes JSONSequenceMax is refused
// (checkBudget).
func RepublishedFrameMaxBytes(sourceLimit int64, contextCap int) (int64, error) {
	size, err := MailboxMaxMsgSize(sourceLimit, contextCap)
	if err != nil {
		return 0, err
	}
	return checkBudget(size+RepublishHeaderGrowthBytes, "source limit", sourceLimit)
}

// ServiceFrameHeaderMaxBytes is the exact encoded maximum of a service frame's header block under
// a context cap: the larger of a service frame of a session copy, SessionServiceFrameHeaderBaseBytes
// with the Envoy-Session-Contexts line of contextCap ids (65·contextCap − 1 bytes of value, 26 of
// name, separator and end), and RoleServiceFrameHeaderMaxBytes. A cap outside 1 to
// SessionContextsMaxIDs is refused.
func ServiceFrameHeaderMaxBytes(contextCap int) (int, error) {
	if err := checkContextCap(contextCap); err != nil {
		return 0, err
	}
	return max(SessionServiceFrameHeaderBaseBytes+sessionContextsLineBytes(contextCap), RoleServiceFrameHeaderMaxBytes), nil
}

// ServiceFrameMaxBytes is the largest service frame under the source limit and the context cap:
// its header block at ServiceFrameHeaderMaxBytes(contextCap) and the stored copy's body, which the
// source limit bounds. A source limit whose budget passes JSONSequenceMax is refused
// (checkBudget).
func ServiceFrameMaxBytes(sourceLimit int64, contextCap int) (int64, error) {
	if err := checkSourceLimit(sourceLimit); err != nil {
		return 0, err
	}
	header, err := ServiceFrameHeaderMaxBytes(contextCap)
	if err != nil {
		return 0, err
	}
	return checkBudget(int64(header)+sourceLimit, "source limit", sourceLimit)
}

// StoredReadItem is one message of a stored-read page.
type StoredReadItem struct {
	Seq      uint64
	Subject  string
	StoredAt time.Time
	// Envelope is the stored envelope's bytes, which the page carries as standard base64 with
	// padding.
	Envelope []byte
}

// StoredReadPage is one stored-read answer.
type StoredReadPage struct {
	StreamID   string
	Messages   []StoredReadItem
	NextSeq    uint64
	Gap        *CatchupGap
	BoundEnded bool
}

func appendJSONSequence(out []byte, seq uint64) ([]byte, error) {
	if seq > JSONSequenceMax {
		return nil, fmt.Errorf("native: %d is above the largest sequence a JSON body carries", seq)
	}
	return strconv.AppendUint(out, seq, 10), nil
}

func appendStoredReadItem(out []byte, item StoredReadItem) ([]byte, error) {
	if !utf8.ValidString(item.Subject) {
		return nil, errors.New("native: a stored-read item's subject is not valid UTF-8")
	}
	stamp, err := FormatNatsTimeStamp(item.StoredAt)
	if err != nil {
		return nil, err
	}
	out = append(out, `{"seq":`...)
	if out, err = appendJSONSequence(out, item.Seq); err != nil {
		return nil, err
	}
	out = append(out, `,"subject":`...)
	out = AppendJSONString(out, item.Subject)
	out = append(out, `,"stored_at":"`...)
	out = append(out, stamp...)
	out = append(out, `","envelope":"`...)
	out = base64.StdEncoding.AppendEncode(out, item.Envelope)
	return append(out, `"}`...), nil
}

// EncodeStoredReadPage is the JSON text of a stored-read page, fields in this order: stream_id,
// messages (each with seq, subject, stored_at in Nats-Time-Stamp's form and envelope, the stored
// envelope in standard base64), next_seq, gap (null or {kind, first_seq}), bound_ended and
// max_wait_ms StoredReadMaxWaitMs. The answer is published with no header block, so NATS counts
// this payload alone against its message limit.
func EncodeStoredReadPage(page StoredReadPage) ([]byte, error) {
	if !ValidStreamID(page.StreamID) {
		return nil, errors.New("native: the page's stream id is no stream id")
	}
	if len(page.Messages) > StoredReadPageMaxItems {
		return nil, fmt.Errorf("native: a page holds at most %d messages", StoredReadPageMaxItems)
	}
	out := AppendJSONString([]byte(`{"stream_id":`), page.StreamID)
	out = append(out, `,"messages":[`...)
	var err error
	for i, item := range page.Messages {
		if i > 0 {
			out = append(out, ',')
		}
		if out, err = appendStoredReadItem(out, item); err != nil {
			return nil, err
		}
	}
	out = append(out, `],"next_seq":`...)
	if out, err = appendJSONSequence(out, page.NextSeq); err != nil {
		return nil, err
	}
	out = append(out, `,"gap":`...)
	if out, err = AppendCatchupGap(out, page.Gap); err != nil {
		return nil, err
	}
	out = append(out, `,"bound_ended":`...)
	out = strconv.AppendBool(out, page.BoundEnded)
	out = append(out, `,"max_wait_ms":`...)
	out = strconv.AppendInt(out, StoredReadMaxWaitMs, 10)
	return append(out, '}'), nil
}

// DecodeStoredReadPage reads a stored-read page as EncodeStoredReadPage writes it, ignoring a field
// it does not know: a stream_id, at most StoredReadPageMaxItems messages, each with its seq, a
// subject of 1 to SubjectMaxBytes bytes, stored_at in Nats-Time-Stamp's form and its envelope in
// canonical standard base64, next_seq, gap (DecodeCatchupGap), bound_ended and max_wait_ms
// StoredReadMaxWaitMs. The TypeScript twin is decodeStoredReadPage in
// packages/contracts/src/envoy-native-frames.ts.
func DecodeStoredReadPage(raw []byte) (StoredReadPage, error) {
	if err := CheckJSONText(raw); err != nil {
		return StoredReadPage{}, fmt.Errorf("native: a stored-read page: %w", err)
	}
	fields, ok := jsonObject(raw)
	if !ok {
		return StoredReadPage{}, errors.New("native: a stored-read page is not a JSON object")
	}
	var page StoredReadPage
	if page.StreamID, ok = jsonString(fields["stream_id"]); !ok || !ValidStreamID(page.StreamID) {
		return StoredReadPage{}, errors.New("native: the page's stream_id is no stream id")
	}
	var messages []json.RawMessage
	if IsJSONNull(fields["messages"]) || json.Unmarshal(fields["messages"], &messages) != nil || len(messages) > StoredReadPageMaxItems {
		return StoredReadPage{}, fmt.Errorf("native: the page's messages is not a list of at most %d", StoredReadPageMaxItems)
	}
	page.Messages = make([]StoredReadItem, len(messages))
	for i, message := range messages {
		item, err := decodeStoredReadItem(message)
		if err != nil {
			return StoredReadPage{}, fmt.Errorf("native: the page's messages[%d]: %w", i, err)
		}
		page.Messages[i] = item
	}
	if page.NextSeq, ok = WholeNumber(fields["next_seq"], JSONSequenceMax); !ok {
		return StoredReadPage{}, errors.New("native: the page's next_seq is not a sequence")
	}
	gap, present := fields["gap"]
	if !present {
		return StoredReadPage{}, errors.New("native: the page has no gap")
	}
	var err error
	if page.Gap, err = DecodeCatchupGap(gap); err != nil {
		return StoredReadPage{}, err
	}
	if IsJSONNull(fields["bound_ended"]) || json.Unmarshal(fields["bound_ended"], &page.BoundEnded) != nil {
		return StoredReadPage{}, errors.New("native: the page's bound_ended is not true or false")
	}
	if wait, ok := WholeNumber(fields["max_wait_ms"], JSONSequenceMax); !ok || wait != StoredReadMaxWaitMs {
		return StoredReadPage{}, fmt.Errorf("native: the page's max_wait_ms is not %d", StoredReadMaxWaitMs)
	}
	return page, nil
}

func decodeStoredReadItem(raw json.RawMessage) (StoredReadItem, error) {
	fields, ok := jsonObject(raw)
	if !ok {
		return StoredReadItem{}, errors.New("not a JSON object")
	}
	var item StoredReadItem
	if item.Seq, ok = WholeNumber(fields["seq"], JSONSequenceMax); !ok {
		return StoredReadItem{}, errors.New("seq is not a sequence")
	}
	if item.Subject, ok = jsonString(fields["subject"]); !ok || item.Subject == "" || len(item.Subject) > SubjectMaxBytes {
		return StoredReadItem{}, errors.New("subject is not a subject")
	}
	stamp, _ := jsonString(fields["stored_at"])
	if item.StoredAt, ok = ParseNatsTimeStamp(stamp); !ok {
		return StoredReadItem{}, errors.New("stored_at is not a Nats-Time-Stamp")
	}
	envelope, ok := jsonString(fields["envelope"])
	if !ok {
		return StoredReadItem{}, errors.New("envelope is not base64")
	}
	var err error
	if item.Envelope, err = base64.StdEncoding.DecodeString(envelope); err != nil || base64.StdEncoding.EncodeToString(item.Envelope) != envelope {
		return StoredReadItem{}, errors.New("envelope is not canonical standard base64")
	}
	return item, nil
}

// jsonObject is raw as one JSON object's members, and false for any other JSON value.
func jsonObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, false
	}
	return fields, true
}

// jsonString is raw as a JSON string's text, and false for any other JSON value.
func jsonString(raw json.RawMessage) (string, bool) {
	var text string
	if IsJSONNull(raw) || json.Unmarshal(raw, &text) != nil {
		return "", false
	}
	return text, true
}

// StoredReadItemBytes is the encoded bytes item takes in a page, before the comma between it and
// the next: the item with no envelope, and the envelope's padded base64, so the envelope is never
// encoded to be measured.
func StoredReadItemBytes(item StoredReadItem) (int64, error) {
	envelope := base64.StdEncoding.EncodedLen(len(item.Envelope))
	item.Envelope = nil
	encoded, err := appendStoredReadItem(nil, item)
	if err != nil {
		return 0, err
	}
	return int64(len(encoded) + envelope), nil
}

// StoredReadItemMaxBytes is the most bytes one item of a page takes for a stored envelope of
// envelopeBytes bytes: StoredReadItemFixedMaxBytes and the envelope's base64, four characters for
// every three bytes or part of three. An envelope size whose bound passes JSONSequenceMax is
// refused (checkBudget).
func StoredReadItemMaxBytes(envelopeBytes int64) (int64, error) {
	if envelopeBytes < 0 || envelopeBytes > JSONSequenceMax {
		return 0, fmt.Errorf("native: %d is not a byte count", envelopeBytes)
	}
	return checkBudget(StoredReadItemFixedMaxBytes+4*((envelopeBytes+2)/3), "envelope size", envelopeBytes)
}

// StoredReadPageBudgetBytes is the page budget for the source limit: page metadata at
// StoredReadPageMetadataMaxBytes and one item holding a source of the largest admitted size, so
// every page the budget allows fits one such source. The deployed reply limit is at least this. A
// source limit whose budget passes JSONSequenceMax is refused (checkBudget).
func StoredReadPageBudgetBytes(sourceLimit int64) (int64, error) {
	if err := checkSourceLimit(sourceLimit); err != nil {
		return 0, err
	}
	item, err := StoredReadItemMaxBytes(sourceLimit)
	if err != nil {
		return 0, err
	}
	return checkBudget(StoredReadPageMetadataMaxBytes+item, "source limit", sourceLimit)
}

// StoredReadPageTake is how many of the next items, whose encoded sizes are itemBytes in stored
// order, a page of budgetBytes takes: it stops before the item that would carry the page past the
// budget, with the metadata counted at its longest and a comma between items, and at maxItems (at
// most StoredReadPageMaxItems). The service then answers next_seq at the first item it left.
func StoredReadPageTake(itemBytes []int64, budgetBytes int64, maxItems int) (int, error) {
	if maxItems < 1 || maxItems > StoredReadPageMaxItems {
		return 0, fmt.Errorf("native: max %d is not from 1 to %d", maxItems, StoredReadPageMaxItems)
	}
	used := int64(StoredReadPageMetadataMaxBytes)
	taken := 0
	for _, size := range itemBytes {
		if taken == maxItems {
			break
		}
		next := used + size
		if taken > 0 {
			next++
		}
		if next > budgetBytes {
			break
		}
		used = next
		taken++
	}
	return taken, nil
}
