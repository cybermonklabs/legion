package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EventPostKinds is the kind of post each event kind's payload is about: the kind whose table the
// payload's `id` names, and whose own body the payload carries under `body`. They are what
// MarkEventPayload marks: every other kind of either post carries no body of its own. Receipts
// carry no text of the post (comment.delivery, message.delivery, message.accepted and
// message.withdrawn). The message receipts name the message under message_id. A delete event
// (comment.deleted, message.deleted) is built from the post with its body cleared and carries no
// text of the post a reply answers either (the API's deleteEventReplyBlock). The other events of a
// reply also carry the text of the post it answers, which the event log keeps (reply_body and
// reply_block.text, as MarkEventPayload says).
var EventPostKinds = map[string]ItemKind{
	"comment.created":          ItemComment,
	"comment.edited":           ItemComment,
	"comment.answered":         ItemComment,
	"comment.resolved":         ItemComment,
	"comment.reopened":         ItemComment,
	"comment.anchor_refreshed": ItemComment,
	// The two suggestion kinds are a comment's own events under another name (the API's
	// commentAction).
	"suggestion.accepted": ItemComment,
	"suggestion.rejected": ItemComment,
	"message.created":     ItemMessage,
	"message.edited":      ItemMessage,
	"message.answered":    ItemMessage,
}

// EventPost names one post an event names: the kind of post it is, which names the table its id
// is in (ItemKind.ItemTable), and the id. Each kind's ids are its own, so a comment and a message
// of the same id are two posts here.
type EventPost struct {
	Kind ItemKind
	ID   string
}

// EventPostOf is the post the payload of an event of eventType names: none for a kind that carries
// no post's body (EventPostKinds), and none for a payload that names no post. A payload this
// server did not write - an older build's, a test's - need name no post, and is then read as the
// database returned it.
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

// EventPostMarks are the marks a post's author left on it since it was written, as the post itself
// reads with them: when they last replaced its body (comments.edited_at, messages.edited_at), nil
// on a post nobody edited, and when they deleted it and who they are (deleted_at, deleted_by), as
// model.DeletedPostMark reads every other read's copy of that mark. deletedBy is nil where the row
// records no actor, which is the mark an event payload then carries as a null deleted_by.
// quoteCleared is that the comment's stored anchor quote is empty. Only the delete of a comment
// whose insert suggestion no accept made document text, pending or rejected, empties a quote, and
// only its own (the API's clearDeletedPostBody), since that quote is the text the suggestion
// inserted. No other write stores an empty quote - an anchor's quote is refused empty and every
// mark a refresh reads it from covers text. A message carries no anchor, so it is false there.
type EventPostMarks struct {
	editedAt     *time.Time
	deletedAt    *time.Time
	deletedBy    *model.Actor
	quoteCleared bool
}

// ReadEventPostMarks reads the marks of each post of ids that is edited or deleted, in one
// statement over the table of each kind that has an id to read (ItemKind.ItemTable), with whether
// a comment's stored anchor quote is empty (EventPostMarks.quoteCleared). Each id is matched as
// text, through the comments_id_text and messages_id_text indexes, so a payload id that is not a
// uuid cannot fail the read, as it would under a cast of the parameter. Each row names the kind it
// came from, which the id alone does not say.
func ReadEventPostMarks(ctx context.Context, q store.Queryer, ids map[ItemKind][]string) (map[EventPost]EventPostMarks, error) {
	marks := map[EventPost]EventPostMarks{}
	// One select per kind that has an id to read, in a fixed order rather than a map's, each with
	// the parameter its ids are passed as.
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

// MarkEventPayload is the payload of an event of eventType of an edited or a deleted comment or
// message with the marks the post itself reads with. Of an edited post it sets edited_at to the
// time its author last replaced the body: an event keeps the edited_at of the moment it was
// written, null on the post's creation, beside the body as it stood then, so without the post's
// own mark a read of the log would print that body as if nobody had replaced it since. Of a
// deleted post it also takes the body out of the payload: a read of the post's own events says
// that it is deleted and gives no part of what it said, the anchor quote of a deleted comment's
// insert suggestion included, while the events of a reply that quote it keep the preview they
// froze of it (below). The stored row is never rewritten - the log is the record of what
// happened - so every read of the log marks each event of a post at the read (the API's
// attachPostMarks, and issuerecords.Write). The time of each edit stays the created_at of the
// edit's own event.
//
// The frozen previews of another post stay, as the delete leaves them: the reply_body and the
// reply_block.text of a message reply's message.answered and of its message.edited written before
// the delete, and the reply_block.text of a comment reply's comment.created or comment.answered
// and of each later event of that reply written before the delete but its comment.deleted. So do
// the reply_block.quote and reply_block.occurrence of those events, the words of the post the
// reply quotes. A reply's own delete event, message.deleted or comment.deleted, carries no text,
// quote or occurrence of the post it answers whenever it is written, and an event of the reply
// written after the delete carries none of them (ReplyBlocks). Each is part of an event of the
// post that quoted it, and only the quoted post's own events are marked here. So are the document
// events of an accepted suggestion, which are no event of the post: the accept's
// artifact.version, and an artifact.renamed written before the delete, which carries every
// version, keep the name the accept gave the version.
func MarkEventPayload(eventType string, payload []byte, marks EventPostMarks) ([]byte, error) {
	decoded := map[string]any{}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return nil, fmt.Errorf("decode %s payload: %w", eventType, err)
	}
	if marks.editedAt != nil {
		decoded["edited_at"] = marks.editedAt
	}
	if marks.deletedAt != nil {
		// The body, the mark that it was cut short, and a suggestion's replacement text, which is
		// the comment's text too and which the delete clears with the body.
		delete(decoded, "body")
		delete(decoded, "body_truncated")
		delete(decoded, "suggestion")
		// The quote the row holds empty, which every event the comment wrote before its delete
		// carries in its anchor as it stood then. A quote is document text and stays - an accepted
		// insert's, a replace's, a delete's and a plain comment's - but for one: the text an insert
		// suggestion put in the document and no accept made document text, which the comment's own
		// delete emptied with the body.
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
