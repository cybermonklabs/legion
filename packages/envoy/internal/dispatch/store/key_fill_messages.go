package store

const messageKeys = `project_key = k.project_key, owner = k.owner, parties = k.parties`
const messageKeyMismatch = `(t.project_key, t.owner, t.parties) is distinct from (k.project_key, k.owner, k.parties)`

func messageFamilyFills() []keyFill {
	var fills []keyFill
	for _, table := range []struct {
		name string
		key  []string
	}{
		{"session_owners", []string{"session_id", "login"}},
		{"session_titles", []string{"session_id"}},
		{"user_agent_pin", []string{"login", "session_id"}},
		{"user_agent_read", []string{"login", "session_id"}},
		{"user_agent_reply_read", []string{"login", "reply_id::uuid"}},
		{"user_agent_state", []string{"login", "session_id"}},
		{"delivery_session_group_members", []string{"session_id"}},
	} {
		fills = append(fills, keyedFromItem(table.name, table.key, "session_id", "dispatch_session_owner", "", "project_key"))
	}
	fills = append(fills, keyedFromItem("messages", []string{"id::uuid"}, "id", "dispatch_message_owner", "", "project_key"))
	for _, table := range []struct {
		name string
		key  []string
	}{
		{"message_blocks", []string{"message_id::uuid", "block_id"}},
		{"message_block_state", []string{"message_id::uuid"}},
		{"message_block_refs", []string{"message_id::uuid", "block_id", "to_kind", "to_id", "kind"}},
		{"message_deliveries", []string{"message_id::uuid", "attempt::integer"}},
		{"message_send_request_keys", []string{"message_id::uuid"}},
		{"user_agent_thread_dismissed", []string{"message_id::uuid", "login"}},
	} {
		target := ""
		if table.name == "message_block_refs" {
			target = "target_project_key"
		}
		fills = append(fills, keyedFromItem(table.name, table.key, "message_id", "dispatch_message_owner", target, "project_key"))
	}
	return append(fills,
		keyedFromItem("kept_delivery_expiries", []string{"envelope_id", "role", "post_kind", "post_id::uuid"},
			"post_kind, post_id", "dispatch_post_owner", "", "project_key"),
		keyFill{
			Table: "post_body_history", Batch: keyFillBatch,
			Fill: keysetFill("post_body_history", []string{"id::bigint"}, []string{"comment_id", "message_id"}, messageKeys,
				`cross join lateral `+historyPostOwner("b")+` k`, `t.project_key is null and t.owner is null and num_nonnulls(k.project_key, k.owner) = 1`),
			Census: `select count(*) from public.post_body_history t left join lateral ` + historyPostOwner("t") + ` k on true
				where num_nonnulls(t.project_key, t.owner) <> 1 or ` + messageKeyMismatch,
		},
		keyFill{
			Table: "broadcasts", Batch: keyFillBatch,
			Fill: keysetFill("broadcasts", []string{"id::uuid"}, []string{"author", "writer_generation", "writer_person", "target_project_keys"},
				messageKeys+`, target_project_keys = public.dispatch_broadcast_targets(b.id)`, `cross join lateral `+broadcastOwner("b")+` k`,
				`t.project_key is null and t.owner is null and t.target_project_keys is not distinct from b.target_project_keys`),
			Census: `select count(*) from public.broadcasts t cross join lateral ` + broadcastOwner("t") + ` k
				where ` + messageKeyMismatch + ` or t.target_project_keys is distinct from public.dispatch_broadcast_targets(t.id)`,
		},
	)
}

func historyPostOwner(row string) string {
	return `public.dispatch_post_owner(case when ` + row + `.message_id is not null then 'message' else 'comment' end,
		coalesce(` + row + `.message_id, ` + row + `.comment_id))`
}

func broadcastOwner(row string) string {
	return `public.dispatch_broadcast_owner(` + row + `.author, case when ` + row + `.writer_generation is not null then ` + row + `.writer_person end)`
}
