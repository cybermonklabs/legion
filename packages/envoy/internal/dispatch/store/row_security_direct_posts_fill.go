package store

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
)

// The steps of the key fill that direct posts need besides the walks over each table. A step writes one table, so there are
// three. The last one has the name that says to others that every direct post, and all that names one, has its keys.
const (
	directPostsStep           = "direct_posts"
	directPostBroadcastsStep  = "direct_posts_broadcasts"
	directPostRequestKeysStep = "direct_posts_request_keys"
)

// MovedPostWritersStep is the row of key_fills that the release pass CopyMovedPostWriters writes. The key fill runs no step of
// that name.
const MovedPostWritersStep = "moved_post_writers"

func (l RowSecurityList) finishedDirectPost(row string) string {
	return row + ".direct_session_id is not null and not (" + l.unfilledRow("comments", row) + ")"
}

// directPostStep is the step that follows the walk over the table: a row there can look finished although it was written
// while the comments that it takes projects from had none, and the walk passes by a finished row.
func (l RowSecurityList) directPostStep(table string) (keyFill, bool) {
	if !l.holdDirectPosts() {
		return keyFill{}, false
	}
	switch table {
	case "broadcasts":
		return keyFill{table: table, over: "comments", progress: directPostBroadcastsStep, statement: `
	with owed as materialized (
		select distinct sent.id
		from public.comments copied
		join public.broadcasts sent on sent.id = copied.broadcast_id
		where copied.ctid >= $1::tid and copied.ctid < $2::tid and ` + l.finishedDirectPost("copied") + `
			and (not array_remove(copied.target_project_keys || copied.project_key, null) <@ coalesce(sent.copied_project_keys, '{}')
				or copied.project_key is null and not coalesce(sent.copied_owner_required, false))
	), changed as (
		update public.broadcasts sent set project_key = sent.project_key
		from owed
		where sent.id = owed.id
		returning 1
	)
	select (select count(*) from owed), (select count(*) from changed), 0
`}, true
	case "request_keys":
		const kept = `select sent.target_parties as parties where sent.target_owner_required union all select kept.copied_parties where kept.copied_owner_required`
		return keyFill{table: table, over: "comments", progress: directPostRequestKeysStep, twice: true, statement: `
	with sent as materialized (
		select distinct sent.id::text as id, sent.target_project_keys, sent.target_owner_required, sent.target_parties
		from public.comments copied
		join public.broadcasts sent on sent.id = copied.broadcast_id
		where copied.ctid >= $1::tid and copied.ctid < $2::tid and ` + l.finishedDirectPost("copied") + `
	), owed as materialized (
		select kept.ctid as row_place, kept.copied_project_keys is not null as whole,
			array(select distinct held from unnest(kept.copied_project_keys || sent.target_project_keys) held where held is distinct from '` + NobodyTarget + `' order by held)
				|| case when '` + NobodyTarget + `' = any(sent.target_project_keys) then array[null::text] else '{}' end as projects,
			exists (` + kept + `) as owner_required, ` + ownerIntersection(kept) + ` as parties
		from sent
		join public.request_keys kept on kept.recovery ->> 'broadcast_id' = sent.id
		where not sent.target_project_keys <@ coalesce(kept.target_project_keys, '{}')
			or sent.target_owner_required and not coalesce(kept.target_owner_required, false)
	), changed as (
		update public.request_keys kept set copied_project_keys = case when owed.whole then owed.projects end,
			copied_owner_required = case when owed.whole then owed.owner_required end, copied_parties = case when owed.whole then owed.parties else kept.copied_parties end
		from owed
		where kept.ctid = owed.row_place
		returning 1
	)
	select (select count(*) from owed), (select count(*) from changed), 0
`}, true
	}
	return keyFill{}, false
}

func (l RowSecurityList) directPostsStep() keyFill {
	return keyFill{table: "events", over: "comments", progress: directPostsStep, twice: true, render: RowSecurityList.eventsOfDirectPostsSQL, waitsFor: (*Store).directPostsWaitFor}
}

// eventsWithAComment are the types whose event holds a comment, with the post that it answers and the first of its thread.
const eventsWithAComment = `('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')`

// eventsOfDirectPostsSQL stamps the events again that a direct post wrote while no rule said who reads them: they are marked
// for readers of every project. It also finds those without the mark of a comment that is for such readers, and those without
// the keys of the post that they answer. Both stand in this step because it walks the comments once every other step has ended,
// so the keys of each post stand by then.
//
// An event of the last two kinds keeps what it took when it was written, which its sources may no longer name, and the keys of
// its comments come beside that: every project of both, and of the persons only those that each of them admits. A comment
// without keys has none to give, and the event stays as closed as it was. Without copied keys the stamp reads every source
// itself.
func (l RowSecurityList) eventsOfDirectPostsSQL() (string, error) {
	keys, stale, err := l.staleKeys("events")
	if err != nil {
		return "", err
	}
	comments := l.commentsOfAnEvent()
	kept := `select guard.parties from (` + comments + `) p cross join lateral (values (p.project_key is null and p.owner is not null, p.parties),
			(p.target_owner_required, p.target_parties)) guard(required, parties) where guard.required
			union all select t.copied_parties where t.copied_owner_required`
	return `
	with posts as materialized (
		select post.id::text as id from public.comments post
		where post.ctid >= $1::tid and post.ctid < $2::tid and (` + l.finishedDirectPost("post") + ` or '` + EveryProjectTarget + `' = any(post.target_project_keys))
	), named as materialized (
		select event.id from posts join public.events event on event.type in ` + eventsWithAComment + ` and event.payload ->> 'id' = posts.id
		union
		select event.id from posts join public.events event on event.type = 'comment.delivery' and event.payload ->> 'comment_id' = posts.id
		union
		select event.id from posts join public.events event on event.type in ('comment.accepted', 'comment.withdrawn') and event.payload ->> 'comment_id' = posts.id
	), owed as materialized (
		select t.id, lacks.source from named join public.events t on t.id = named.id
		cross join lateral (select not coalesce('` + EveryProjectTarget + `' = any(t.target_project_keys), false)
			and exists (select from (` + comments + `) p where '` + EveryProjectTarget + `' = any(p.target_project_keys)) or ` + l.lacksAnsweredCommentSQL(false) + ` as source) lacks
		where (lacks.source or exists (select from (` + keys + `) k where ` + stale + `)) and ` + plannedAsFewRows("t") + `
	), joined as materialized (
		select t.id,
			array(select distinct held from (select unnest(t.copied_project_keys) union all
				select project from (` + comments + `) p cross join lateral unnest(p.project_key || p.target_project_keys) project where project <> '` + NobodyTarget + `' and project is distinct from t.subject_project) known(held) order by held)
				|| case when exists (select from (` + comments + `) p where '` + NobodyTarget + `' = any(p.target_project_keys)) then array[null::text] else '{}' end as projects,
			exists (` + kept + `) as owner_required, ` + ownerIntersection(kept) + ` as parties
		from owed join public.events t on t.id = owed.id
		where owed.source and t.copied_project_keys is not null
	), changed as (
		update public.events event set subject_project = event.subject_project,
			copied_project_keys = case when owed.source then joined.projects else event.copied_project_keys end,
			copied_owner_required = case when owed.source then joined.owner_required else event.copied_owner_required end,
			copied_parties = coalesce(joined.parties, event.copied_parties)
		from owed left join joined on joined.id = owed.id
		where event.id = owed.id
		returning 1
	)
	select (select count(*) from owed), (select count(*) from changed), 0
`, nil
}

// commentsOfAnEvent reads the comments whose keys an event t copies: its own, and those that it answers.
func (l RowSecurityList) commentsOfAnEvent() string {
	var on []string
	for _, edge := range edgesThatCopy(l["events"].edges(), true) {
		if edge.Table == "comments" && !slices.Contains(on, edge.On) {
			on = append(on, edge.On)
		}
	}
	return "select p.project_key, p.owner, p.parties, p.target_project_keys, p.target_owner_required, p.target_parties from public.comments p where " +
		strings.Join(on, "\n\t\t\tunion all select p.project_key, p.owner, p.parties, p.target_project_keys, p.target_owner_required, p.target_parties from public.comments p where ")
}

// stepsBeforeDirectPosts are the steps that end before the last one of the direct posts begins: comments, and each table
// that takes keys from one, also by way of another table, with the steps for the errors of its attempts.
func (l RowSecurityList) stepsBeforeDirectPosts() []string {
	reached := map[string]bool{"comments": true}
	l.holdDependents(reached)
	steps := []string{directPostBroadcastsStep, directPostRequestKeysStep}
	for _, name := range slices.Sorted(maps.Keys(reached)) {
		if l[name].installed() && name != filledLast {
			steps = append(steps, withErrorSteps(name)...)
		}
	}
	return steps
}

func withErrorSteps(table string) []string {
	if _, written := errorReceipts[table]; written {
		return []string{table, errorAuthorStepOf(table), errorReceiptsStep(table)}
	}
	return []string{table}
}

// directPostsWaitFor says what the last step of the direct posts waits for. Only a database that holds a direct post needs
// the pass that brings the facts of the messages, and only until that pass has once found nothing more to bring: a comment
// made from a message after this file has them from its stamp.
func (s *Store) directPostsWaitFor(ctx context.Context) (string, error) {
	var writers bool
	var steps []string
	if err := s.Pool.QueryRow(ctx, `select exists (select from public.comments where direct_session_id is not null)
			and not exists (select from public.key_fills where table_name = $2 and done_at is not null),
		array(select step from unnest($1::text[]) step where not exists (select from public.key_fills where table_name = step and done_at is not null) order by step)`,
		RowSecurityClasses.stepsBeforeDirectPosts(), MovedPostWritersStep).Scan(&writers, &steps); err != nil {
		return "", fmt.Errorf("read what the last step of the direct posts waits for: %w", ProgressRowGone(ErrKeyFillsGone, err))
	}
	switch {
	case writers:
		return "the release pass moved-post-writers-copy", nil
	case len(steps) != 0:
		return "the steps " + strings.Join(steps, ", "), nil
	}
	return "", nil
}

// walksItsTable says whether the step gives each row of its table the keys that the registry says, rather than running a
// statement of its own.
func (fill keyFill) walksItsTable() bool {
	return fill.statement == "" && fill.places == "" && fill.render == nil
}

func errorAuthorStepOf(table string) string { return table + "_error_author" }

func errorReceiptsStep(table string) string { return table + "_error_receipts" }

func (s *Store) stepWaits(ctx context.Context, log *slog.Logger, fill keyFill) (bool, error) {
	if fill.waitsFor == nil {
		return false, nil
	}
	reason, err := fill.waitsFor(s, ctx)
	if err == nil && reason != "" {
		log.Info("dispatch: a step of the key fill waits", "step", fill.progress, "for", reason)
	}
	return reason != "", err
}
