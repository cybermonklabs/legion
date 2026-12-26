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

func checkSourceLimit(sourceLimit int64) error {
	if sourceLimit < 1 || sourceLimit > JSONSequenceMax {
		return fmt.Errorf("native: source limit %d is not a positive byte count", sourceLimit)
	}
	return nil
}

func checkBudget(budget int64, input string, value int64) (int64, error) {
	if budget > JSONSequenceMax {
		return 0, fmt.Errorf("native: %s %d gives a budget past %d bytes", input, value, int64(JSONSequenceMax))
	}
	return budget, nil
}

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

func RepublishedFrameMaxBytes(sourceLimit int64, contextCap int) (int64, error) {
	size, err := MailboxMaxMsgSize(sourceLimit, contextCap)
	if err != nil {
		return 0, err
	}
	return checkBudget(size+RepublishHeaderGrowthBytes, "source limit", sourceLimit)
}

func ServiceFrameHeaderMaxBytes(contextCap int) (int, error) {
	if err := checkContextCap(contextCap); err != nil {
		return 0, err
	}
	return max(SessionServiceFrameHeaderBaseBytes+sessionContextsLineBytes(contextCap), RoleServiceFrameHeaderMaxBytes), nil
}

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

type StoredReadItem struct {
	Seq      uint64
	Subject  string
	StoredAt time.Time
	Envelope []byte
}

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

func StoredReadItemBytes(item StoredReadItem) (int64, error) {
	envelope := base64.StdEncoding.EncodedLen(len(item.Envelope))
	item.Envelope = nil
	encoded, err := appendStoredReadItem(nil, item)
	if err != nil {
		return 0, err
	}
	return int64(len(encoded) + envelope), nil
}

func StoredReadItemMaxBytes(envelopeBytes int64) (int64, error) {
	if envelopeBytes < 0 || envelopeBytes > JSONSequenceMax {
		return 0, fmt.Errorf("native: %d is not a byte count", envelopeBytes)
	}
	return checkBudget(StoredReadItemFixedMaxBytes+4*((envelopeBytes+2)/3), "envelope size", envelopeBytes)
}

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

func StoredReadPageTake(itemBytes []int64, budgetBytes int64, maxItems int) (int, error) {
	if maxItems < 1 || maxItems > StoredReadPageMaxItems {
		return 0, fmt.Errorf("native: max %d is not from 1 to %d", maxItems, StoredReadPageMaxItems)
	}
	return pageTake(itemBytes, StoredReadPageMetadataMaxBytes, budgetBytes, maxItems), nil
}

func pageTake[N int | int64](itemBytes []N, overhead, budget N, maxItems int) int {
	used, taken := overhead, 0
	for _, size := range itemBytes {
		if taken == maxItems {
			break
		}
		next := used + size
		if taken > 0 {
			next++
		}
		if next > budget {
			break
		}
		used, taken = next, taken+1
	}
	return taken
}
