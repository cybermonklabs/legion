package asof_test

import "time"

func init() {
	entity := messagePost.postEntity(oldShadowMessages)
	entity.ownerColumns = []string{"issue_key"}
	// The shadow's row gate is the message's own created_at, which needs no event.
	entity.times += ` union all select created_at from public.messages`
	entity.commits = append(entity.commits, historyCommitRow{
		name:     "a direct message, which no issue owns, records its event",
		write:    historyWrite{owner{}, "message.created", messagePost.payload(postB, owner{}, "Direct", time.Time{}, time.Time{})},
		recorded: true,
		columns:  map[string]any{"message_id": postB, "issue_key": nil, "payload_body": "Direct", "body": "Direct"},
	})
	registerHistory(entity)
}
