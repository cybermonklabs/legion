package docs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
)

const documentMoveQuery = "move_repair"
const documentMovePrefix = "dispatch-move/1:"
const documentMoveCapability = documentMovePrefix + "ready:"
const documentMoveHistory = documentMovePrefix + "history"

var errMoveRecord = errors.New("the document's move record is invalid")

type moveRecordFrame struct {
	Item *crdt.ID        `json:"item"`
	Move json.RawMessage `json:"move"`
}

type queuedMoveRecord struct {
	move json.RawMessage
	size int
}

type moveRecordQueue struct {
	enabled           atomic.Bool
	historyRequested  atomic.Bool
	lastStateTransfer atomic.Bool
	mu                sync.Mutex
	waiting           map[crdt.ID]queuedMoveRecord
	bytes             int
}

func (q *moveRecordQueue) isStateTransfer() bool { return q.lastStateTransfer.Load() }

func (q *moveRecordQueue) collect(payload []byte) (bool, error) {
	d := encoding.NewDecoder(payload)
	text, err := d.ReadVarString()
	if err != nil || !strings.HasPrefix(text, documentMovePrefix) {
		return false, nil
	}
	if d.Remaining() != 0 {
		return true, errMoveRecord
	}
	if text == documentMoveHistory {
		q.historyRequested.Store(true)
		return true, nil
	}
	var record moveRecordFrame
	if err := json.Unmarshal([]byte(text[len(documentMovePrefix):]), &record); err != nil {
		return true, fmt.Errorf("%w: %v", errMoveRecord, err)
	}
	if record.Item == nil || len(record.Move) == 0 || record.Move[0] != '{' {
		return true, errMoveRecord
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.waiting == nil {
		q.waiting = make(map[crdt.ID]queuedMoveRecord)
	}
	item := *record.Item
	if previous, exists := q.waiting[item]; exists {
		if !bytes.Equal(previous.move, record.Move) {
			return true, fmt.Errorf("%w: two descriptions of the same update item", errMoveRecord)
		}
		return true, nil
	}
	if len(payload) > maxMoveRecordBytes-q.bytes {
		return true, fmt.Errorf("%w: too many records before their updates", errMoveRecord)
	}
	q.waiting[item] = queuedMoveRecord{move: record.Move, size: len(payload)}
	q.bytes += len(payload)
	return true, nil
}

func (q *moveRecordQueue) take(update []byte) ([]json.RawMessage, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.waiting) == 0 {
		return nil, nil
	}
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		return nil, err
	}
	var matched []crdt.ID
	for item := range q.waiting {
		if ids.Inserts.HasID(item) {
			matched = append(matched, item)
		}
	}
	slices.SortFunc(matched, func(left, right crdt.ID) int {
		if left.Client != right.Client {
			return cmp.Compare(left.Client, right.Client)
		}
		return cmp.Compare(left.Clock, right.Clock)
	})
	records := make([]json.RawMessage, 0, len(matched))
	for _, item := range matched {
		record := q.waiting[item]
		records = append(records, record.move)
		q.bytes -= record.size
		delete(q.waiting, item)
	}
	return records, nil
}

type moveHistoryFrame struct {
	Generation string              `json:"generation"`
	Deletes    int64               `json:"deletes"`
	Characters []moveCharacterLink `json:"characters"`
	Elements   []moveElementLink   `json:"elements"`
	Slots      []moveSlotLink      `json:"slots"`
	Closed     []moveItemID        `json:"closed"`
}

func (s *Service) moveHistoryStateless(ctx context.Context, room, challenge string) string {
	prefix := documentMoveHistory + ":" + challenge + ":"
	unavailable := prefix + `{"unavailable":true}`
	history, err := readMoveMappings(ctx, s.queryFrom(ctx), room)
	if err != nil {
		s.log().Warn("dispatch: could not read a document's move history", "room", room, "error", LoggedError(err))
		return unavailable
	}
	c := history.Correspondence
	reply, err := json.Marshal(moveHistoryFrame{
		Generation: strconv.FormatInt(history.Generation, 10),
		Deletes:    history.Deletes,
		Characters: c.Characters,
		Elements:   c.Elements,
		Slots:      c.Slots,
		Closed:     c.Closed,
	})
	if err != nil {
		return unavailable
	}
	if limit := s.srv.PeerWriteQueueBytes; limit > 0 && int64(len(prefix)+len(reply)+len(room)+maxDocumentMessageHeader) > limit {
		return unavailable
	}
	return prefix + string(reply)
}
