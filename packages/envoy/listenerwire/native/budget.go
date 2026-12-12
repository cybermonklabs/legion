package native

import (
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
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
	out = appendJSONString(out, item.Subject)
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
	out := appendJSONString([]byte(`{"stream_id":`), page.StreamID)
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
	if page.Gap == nil {
		out = append(out, "null"...)
	} else {
		if !slices.Contains(catchupGapKinds, page.Gap.Kind) {
			return nil, fmt.Errorf("native: %q is no catch-up gap kind", page.Gap.Kind)
		}
		out = append(out, `{"kind":`...)
		out = appendJSONString(out, page.Gap.Kind)
		out = append(out, `,"first_seq":`...)
		if out, err = appendJSONSequence(out, page.Gap.FirstSeq); err != nil {
			return nil, err
		}
		out = append(out, '}')
	}
	out = append(out, `,"bound_ended":`...)
	out = strconv.AppendBool(out, page.BoundEnded)
	out = append(out, `,"max_wait_ms":`...)
	out = strconv.AppendInt(out, StoredReadMaxWaitMs, 10)
	return append(out, '}'), nil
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
// envelopeBytes bytes, computed from the codec: seq at JSONSequenceMax's digits; subject at
// SubjectMaxBytes with every byte at its longest JSON escape, six bytes (\u00xx); stored_at at 30
// characters; and the envelope's base64, four characters for every three bytes or part of three.
// An envelope size whose bound passes JSONSequenceMax is refused (checkBudget).
func StoredReadItemMaxBytes(envelopeBytes int64) (int64, error) {
	if envelopeBytes < 0 || envelopeBytes > JSONSequenceMax {
		return 0, fmt.Errorf("native: %d is not a byte count", envelopeBytes)
	}
	const shape = `{"seq":,"subject":"","stored_at":"","envelope":""}`
	digits := len(strconv.FormatInt(JSONSequenceMax, 10))
	stamp := len("2006-01-02T15:04:05.999999999Z")
	return checkBudget(int64(len(shape)+digits+6*SubjectMaxBytes+stamp)+4*((envelopeBytes+2)/3), "envelope size", envelopeBytes)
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
