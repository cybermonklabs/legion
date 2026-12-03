package askreplay

import (
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// postTexts dates a post's texts from its record: the text after each of its state events, from
// that event's time to the next one's, nil where no record holds it. It is the rule a past-time
// read of a post gives its body by (asof's postBodyAtCut) and names absent by
// (asof.CommentBodiesNotGivenStatement), over what the export read through the API:
//   - a deleted post's body is empty at every time a read gives it (decision 14), and no record
//     holds the body it had before its delete, whose event and history row hold none: its text
//     is nil before its delete and empty from it;
//   - otherwise the text after an event is the event's own body where the event holds it whole;
//   - else, where the event holds only the first part of the body (body_truncated), the body the
//     post's next edit or delete replaced, which that rewrite's history row keeps: every edit and
//     delete from the time post_body_history began wrote one row, so the rows are the post's last
//     rewrites, one each, in order;
//   - else, with no rewrite after the event, the present body;
//   - else no record holds it: the first rewrite after the event was made before
//     post_body_history began.
//
// The export reads a post's history only where an event edited or deleted it, and its present
// body only where an event holds no whole body (records.go): a text that would come from a read
// the export skipped is an error, never an unknown text.
func postTexts(post *Post) ([]TextAt, error) {
	if len(post.Events) == 0 {
		return nil, errors.New("field events is empty")
	}
	types, edited, deleted := asof.CommentStateTypes(), "comment.edited", "comment.deleted"
	if post.Kind == "message" {
		types, edited, deleted = asof.MessageStateTypes(), "message.edited", "message.deleted"
	} else if post.Kind != "comment" {
		return nil, fmt.Errorf("field kind %q is no kind of post", post.Kind)
	}
	var rewrites []int
	deletedAt := -1
	for index, event := range post.Events {
		if !slices.Contains(types, event.Type) {
			return nil, fmt.Errorf("field events: %q is no state event of a %s", event.Type, post.Kind)
		}
		if index > 0 && event.At.Before(post.Events[index-1].At) {
			return nil, fmt.Errorf("field events: the event at %s comes before the one at %s", event.At, post.Events[index-1].At)
		}
		if event.Type == edited || event.Type == deleted {
			rewrites = append(rewrites, index)
		}
		if event.Type == deleted && deletedAt < 0 {
			deletedAt = index
		}
	}
	if post.History == nil && len(rewrites) > 0 {
		return nil, fmt.Errorf("field history: the export did not read the history of a post with %d edits and deletes", len(rewrites))
	}
	unkept := len(rewrites) - len(post.History)
	if unkept < 0 {
		return nil, fmt.Errorf("field history: %d bodies kept for %d edits and deletes", len(post.History), len(rewrites))
	}
	empty := ""
	texts := make([]TextAt, len(post.Events))
	for index, event := range post.Events {
		texts[index].At = event.At
		switch {
		case deletedAt >= 0 && index < deletedAt:
		case deletedAt >= 0:
			texts[index].Body = &empty
		case event.Body != nil && !event.Cut:
			texts[index].Body = event.Body
		default:
			next := slices.IndexFunc(rewrites, func(rewrite int) bool { return rewrite > index })
			switch {
			case next < 0 && post.Body == nil:
				return nil, fmt.Errorf("field body: the export did not read the present body, which is the text after the event at %s", event.At.Format(timeLayout))
			case next < 0:
				texts[index].Body = post.Body
			case next >= unkept:
				texts[index].Body = &post.History[next-unkept].Body
			}
		}
	}
	return texts, nil
}
