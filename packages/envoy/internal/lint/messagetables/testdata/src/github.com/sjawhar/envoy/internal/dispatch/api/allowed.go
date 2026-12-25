package api

import (
	"context"
	"fmt"
	"log/slog"
)

// routeRow is a route row of /api/v2, whose Resource names the resource of its path, not a table.
type routeRow struct {
	Resource string
	Path     string
}

var messageRoutes = []routeRow{
	{Resource: "messages", Path: "/api/v2/messages/{id}"}, // allowed: the Resource of a route row, and a path segment
}

// quantity counts a noun: the plural after its singular names no table.
func quantity(count int, singular, plural string) string {
	if count == 1 {
		return fmt.Sprintf("1 %s", singular)
	}
	return fmt.Sprintf("%d %s", count, plural)
}

func describeLimit(perMinute int) string {
	return fmt.Sprintf("listener sender limit: %s a minute", quantity(perMinute, "message", "messages")) // allowed: a counted noun
}

// isItemSegment reads a path segment of a page's address.
func isItemSegment(parts []string) bool {
	return parts[2] == "asks" || parts[2] == "comments" || parts[2] == "messages" // allowed: an operand of ==
}

// wireMessage is a stored event's payload, whose JSON keys name no table.
type wireMessage struct {
	MessageID string   `json:"message_id"` // allowed: a struct tag
	Messages  []string `json:"messages"`   // allowed: a struct tag
}

// logBatch is a log of a batch of NATS messages, whose attribute key "messages" names no table.
func logBatch(ctx context.Context, log *slog.Logger, pending []string) {
	log.Warn("buffered messages were not delivered", "messages", len(pending), "leaving", 1) // allowed: a key of a Logger's method
	log.ErrorContext(ctx, "fetch failed", "durable", "ci", "messages", len(pending))         // allowed: a key after another pair
	log.Info("fetched", slog.Int("count", 1), "messages", len(pending))                      // allowed: a key after an Attr
	log.With("messages", len(pending)).Info("fetched")                                       // allowed: a key of With
	slog.Info("fetched", "messages", len(pending))                                           // allowed: a key of slog's function
	log.LogAttrs(ctx, slog.LevelInfo, "fetched", slog.Int("messages", len(pending)))         // allowed: an Attr's key
	log.Info("fetched", slog.Group("messages", "count", len(pending)))                       // allowed: a group's key
	log.Info("fetched", slog.Attr{Key: "messages", Value: slog.IntValue(len(pending))})      // allowed: an Attr's Key
}

// reads holds what names no message table: a route's path, a JSON key of a stored event or a
// recovery point, a comment table, a table whose name only starts with a message table's, a file
// of the module, and words of a sentence.
func reads(t tx) {
	t.Exec("POST /api/v1/issues/{key}/messages")                                                           // allowed: a route's path
	t.Exec("select recovery->>'message_id' from request_keys where recovery ? 'message_id'")               // allowed: a JSON key of a recovery point
	t.Exec("select payload->>'message_id' from events where type = 'message.created'")                     // allowed: a JSON key of a stored event
	t.Exec("select id, body from comments where id = $1")                                                  // allowed: a comment table
	t.Exec("insert into comment_deliveries (comment_id, target, attempt) values ($1, $2, 1)")              // allowed: a comment table
	t.Exec("insert into post_body_history (comment_id, body, edited_by) values ($1, $2, $3)")              // allowed: the comment column of a shared table
	t.Exec("insert into item_person_mentions (comment_id, ask_id, login, writer) values ($1, $2, $3, $4)") // allowed: the comment column of a shared table
	t.Exec("select 1 from messages_archive")                                                               // allowed: another table
	t.Exec("see api/messages.go for the route")                                                            // allowed: a file of the module
	t.Exec("the session reads its messages from the listener")                                             // allowed: words of a sentence
}

// keepReplacedBody is the base's history step (api/post_history.go), whose column comes from the
// item kind's storage at run time: the statement names no message column, and the table's name
// is judged where the storage writes it.
func keepReplacedBody(t tx, column string) {
	t.Exec(`insert into post_body_history (` + column + `, body, edited_by) values ($1, $2, $3)`) // allowed: the column is a run-time value
}

// baseReader is a reader of the base that an entry of Allowed names.
func baseReader(t tx) {
	t.Exec("select body from messages where id = $1") // allowed: an entry of Allowed
}
