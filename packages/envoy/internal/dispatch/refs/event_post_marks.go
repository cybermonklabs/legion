package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var EventPostKinds = map[string]ItemKind{
	"comment.created":          ItemComment,
	"comment.edited":           ItemComment,
	"comment.answered":         ItemComment,
	"comment.resolved":         ItemComment,
	"comment.reopened":         ItemComment,
	"comment.anchor_refreshed": ItemComment,
	"suggestion.accepted":      ItemComment,
	"suggestion.rejected":      ItemComment,
	"message.created":          ItemMessage,
	"message.edited":           ItemMessage,
	"message.answered":         ItemMessage,
}

type EventPost struct {
	Kind ItemKind
	ID   string
}

func EventPostOf(eventType string, payload []byte) (EventPost, bool) {
	kind, carriesBody := EventPostKinds[eventType]
	if !carriesBody {
		return EventPost{}, false
	}
	var header struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(payload, &header); err != nil || header.ID == "" {
		return EventPost{}, false
	}
	return EventPost{Kind: kind, ID: header.ID}, true
}

type EventPostMarks struct {
	editedAt     *time.Time
	deletedAt    *time.Time
	deletedBy    *model.Actor
	quoteCleared bool
}

func ReadEventPostMarks(ctx context.Context, q store.Queryer, ids map[ItemKind][]string) (map[EventPost]EventPostMarks, error) {
	marks := map[EventPost]EventPostMarks{}
	selects, arguments := []string{}, []any{}
	for _, kind := range []ItemKind{ItemComment, ItemMessage} {
		if len(ids[kind]) == 0 {
			continue
		}
		items, _, err := kind.ItemTable()
		if err != nil {
			return nil, err
		}
		quoteCleared := "false"
		if kind == ItemComment {
			quoteCleared = "coalesce(anchor->>'quote' = '', false)"
		}
		arguments = append(arguments, ids[kind])
		selects = append(selects, fmt.Sprintf(`
		select '%s'::text, id::text, edited_at, deleted_at, deleted_by, %s from %s
		where id::text = any($%d::text[]) and (edited_at is not null or deleted_at is not null)`, kind, quoteCleared, items, len(arguments)))
	}
	if len(selects) == 0 {
		return marks, nil
	}
	rows, err := q.Query(ctx, strings.Join(selects, "\n\t\tunion all"), arguments...)
	if err != nil {
		return nil, fmt.Errorf("read the corrected posts of an event page: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key EventPost
		var kind string
		var editedAt, deletedAt *time.Time
		var deletedBy []byte
		var quoteCleared bool
		if err := rows.Scan(&kind, &key.ID, &editedAt, &deletedAt, &deletedBy, &quoteCleared); err != nil {
			return nil, fmt.Errorf("read the corrected posts of an event page: %w", err)
		}
		key.Kind = ItemKind(kind)
		mark := EventPostMarks{editedAt: editedAt, quoteCleared: quoteCleared}
		var err error
		if mark.deletedAt, mark.deletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return nil, fmt.Errorf("post %s: %w", key.ID, err)
		}
		marks[key] = mark
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the corrected posts of an event page: %w", err)
	}
	return marks, nil
}

func MarkEventPayload(eventType string, payload []byte, marks EventPostMarks) ([]byte, error) {
	decoded := map[string]any{}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return nil, fmt.Errorf("decode %s payload: %w", eventType, err)
	}
	if marks.editedAt != nil {
		decoded["edited_at"] = marks.editedAt
	}
	if marks.deletedAt != nil {
		delete(decoded, "body")
		delete(decoded, "body_truncated")
		delete(decoded, "suggestion")
		if anchor, ok := decoded["anchor"].(map[string]any); ok && marks.quoteCleared {
			anchor["quote"] = ""
		}
		decoded["deleted_at"] = marks.deletedAt
		decoded["deleted_by"] = marks.deletedBy
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		return nil, fmt.Errorf("encode %s payload: %w", eventType, err)
	}
	return encoded, nil
}
