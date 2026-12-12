package events

// controlAppendSQL is the append statement the gatecontrol build sends (GateControl): queueAppend's
// statement without the two parts that keep the issue lists, the insert's issue_list member and
// the upsert of issue_last_event, so with the parameters that leaves, the logins from $8, and five
// columns back. The write-cost gate's control server sends it so that no write pays for either
// part, no append reads issue_resolved, and the server serves a database that has no
// issue_last_event and no ancestors or copies on issue_resolved. Each argument is queueAppend's:
// the stored payload, logins and closed_at expressions of the event's kind.
func controlAppendSQL(storedPayload, storedLogins, storedClosedAt string) string {
	return `
		with appended as (
			insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify, published_at)
			values ($1, $2, $3, ` + nextOwnerSeq + `, $4, $5, ` + storedPayload + `, $7,
				case when $4 = 'message.withdrawn' then now() end)
			returning id, seq, created_at, ` + storedLogins + ` as thread_logins, ` + storedClosedAt + ` as closed_at
		), issue as (
			update issues set last_seq = appended.seq, last_event_at = appended.created_at, last_event_at_seq = appended.seq,
				updated_at = greatest(issues.updated_at, appended.created_at)
			from appended where issues.key = $1
		), artifact as (
			update artifacts set last_seq = appended.seq from appended where artifacts.id = $2
		), project as (
			update projects set last_seq = appended.seq from appended where projects.key = $3
		)
		select id, seq, created_at, thread_logins, closed_at from appended
	`
}
