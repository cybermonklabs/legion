//go:build testhooks

package store

import (
	"maps"
	"testing"
)

const ofComment, ofPost, ofKind = "comment_id = $1::uuid", "post_id = $1::uuid", "id = $1::text"

// belowAComment is a row in each table whose rows a reader finds by the comment that they take keys from. post is the column
// that names the comment. Where a row has a label for its project, the label is that of the comment's issue or document.
var belowAComment = map[string]struct {
	values map[string]any
	post   string
	where  string
}{
	"comment_acceptances":                 {nil, "comment_id", ofComment},
	"comment_block_state":                 {nil, "comment_id", ofComment},
	"comment_block_texts":                 {nil, "comment_id", ofComment},
	"comment_blocks":                      {map[string]any{"position": 1}, "comment_id", ofComment},
	"comment_deliveries":                  {map[string]any{"target": "role:tester", "attempt": 1, "delivery": "btw", "state": "sent"}, "comment_id", ofComment},
	"comment_fallback_copies":             {map[string]any{"target": "role:tester"}, "comment_id", ofComment},
	"comment_mentions":                    {map[string]any{"delivery": "btw"}, "comment_id", ofComment},
	"comment_send_request_keys":           {nil, "comment_id", ofComment},
	"comment_thread_follows":              {nil, "comment_id", ofComment},
	"user_agent_comment_thread_dismissed": {nil, "comment_id", ofComment},
	"item_person_mentions":                {map[string]any{"login": "dave"}, "comment_id", ofComment},
	"post_body_history":                   {nil, "comment_id", ofComment},
	"delivery_intents":                    {map[string]any{"post_kind": "comment", "reason": "mention", "state": "sent", "delivery": "btw"}, "post_id", ofPost},
	"kept_delivery_expiries":              {map[string]any{"post_kind": "comment"}, "post_id", ofPost},
	"search_text_versions":                {map[string]any{"kind": "comment", "body_from": "event"}, "id", ofKind},
	"user_threads":                        {map[string]any{"kind": "comment", "login": "dave"}, "thread_id", "thread_id = $1::uuid"},
}

// plantBelowAComment stores the table's row below the comment, stamped as the schema of that moment stamps it. project is the
// label of the comment's issue or document, and empty where that is in no project.
func plantBelowAComment(t *testing.T, database *Store, name, comment, project string) {
	t.Helper()
	row := belowAComment[name]
	values := map[string]any{row.post: comment}
	maps.Copy(values, row.values)
	if name == "search_text_versions" || name == "user_threads" {
		values["project_key"] = project
	}
	changeRow(t, database, "delete from public."+name+" where "+row.where, comment)
	plant(t, database, name, values)
	key := RowSecurityClasses[name].KeyColumn()
	changeRow(t, database, "update public."+name+" set "+key+" = "+key+" where "+row.where, comment)
}
