package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type userIssueState struct {
	Pinned      bool     `json:"pinned"`
	LastReadSeq int      `json:"last_read_seq"`
	Dismissed   []string `json:"dismissed"`
	Seq         int64    `json:"seq"`
}

type userState map[string]userIssueState

func (s *server) getUserState(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		select issue_key, pinned, last_read_seq, dismissed, seq
		from user_issue_state where login = $1 order by issue_key
	`, actor.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	state := userState{}
	for rows.Next() {
		var key string
		var value userIssueState
		var dismissed []byte
		if err := rows.Scan(&key, &value.Pinned, &value.LastReadSeq, &dismissed, &value.Seq); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := json.Unmarshal(dismissed, &value.Dismissed); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		state[key] = value
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, state)
}

type userIssueStateInput struct {
	Pinned      *bool        `json:"pinned"`
	LastReadSeq *int         `json:"last_read_seq"`
	Dismissed   *[]string    `json:"dismissed"`
	Seq         *int64       `json:"seq"`
	Actor       *model.Actor `json:"actor"`
}

type userStateStaleError struct {
	Code  string         `json:"code"`
	Error string         `json:"error"`
	State userIssueState `json:"state"`
}

func (s *server) putUserState(w http.ResponseWriter, r *http.Request) {
	var input userIssueStateInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	if actor, ok = s.actSessionFromBody(w, r, actor, input.Actor); !ok {
		return
	}
	if err := lastReadSeqRefusal(input.LastReadSeq); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Dismissed != nil {
		warnOfALoneCR(r, "dismissed", (*input.Dismissed)...)
	}
	value, err := s.writeUserIssueState(r.Context(), actor, r.PathValue("key"), input)
	var stale *userStateStale
	if errors.As(err, &stale) {
		code, status := refusalPair(r, apicode.StateStale)
		WriteJSON(w, status, userStateStaleError{Code: code, Error: stale.Error(), State: stale.state})
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, value)
}

func lastReadSeqRefusal(seq *int) error {
	if seq != nil && (*seq < 0 || !fitsIntegerColumn(*seq)) {
		return errorf(apicode.InvalidState, "last_read_seq must be from 0 to %d", maxIntegerColumn)
	}
	return nil
}

type userStateStale struct {
	state userIssueState
}

func (stale *userStateStale) Error() string { return "user state was updated by another write" }

func (s *server) writeUserIssueState(ctx context.Context, actor model.Actor, key string, input userIssueStateInput) (userIssueState, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return userIssueState{}, err
	}
	defer tx.Rollback(ctx)
	value, event, err := s.writeUserIssueStateIn(ctx, tx, actor, key, input)
	if err != nil {
		return userIssueState{}, err
	}
	if event, err = s.appendEvent(ctx, tx, event); err != nil {
		return userIssueState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return userIssueState{}, err
	}
	s.publish(ctx, event)
	return value, nil
}

func (s *server) writeUserIssueStateIn(ctx context.Context, tx pgx.Tx, actor model.Actor, key string, input userIssueStateInput) (userIssueState, model.Event, error) {
	var project string
	if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return userIssueState{}, model.Event{}, errorf(apicode.NotFound, "issue %s not found", key)
		}
		return userIssueState{}, model.Event{}, err
	}
	value := userIssueState{Dismissed: []string{}}
	var encodedDismissed []byte
	err := store.LockOwnerAndRead(ctx, tx, store.ProjectOwner(project), `
		select pinned, last_read_seq, dismissed, seq
		from user_issue_state where login = $1 and issue_key = $2
	`, []any{actor.ID, key}, &value.Pinned, &value.LastReadSeq, &encodedDismissed, &value.Seq)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return userIssueState{}, model.Event{}, err
	default:
		if err := json.Unmarshal(encodedDismissed, &value.Dismissed); err != nil {
			return userIssueState{}, model.Event{}, err
		}
	}
	if input.Seq != nil && *input.Seq <= value.Seq {
		return userIssueState{}, model.Event{}, &userStateStale{state: value}
	}
	previous := value
	if input.Pinned != nil {
		value.Pinned = *input.Pinned
	}
	if input.LastReadSeq != nil {
		value.LastReadSeq = *input.LastReadSeq
	}
	if input.Dismissed != nil {
		value.Dismissed = *input.Dismissed
	}
	if input.Seq != nil {
		value.Seq = *input.Seq
	}
	encodedDismissed, err = encodeJSON(value.Dismissed)
	if err != nil {
		return userIssueState{}, model.Event{}, err
	}
	changed := []string{}
	if previous.Pinned != value.Pinned {
		changed = append(changed, "pinned")
	}
	if previous.LastReadSeq != value.LastReadSeq {
		changed = append(changed, "last_read_seq")
	}
	if !slices.Equal(previous.Dismissed, value.Dismissed) {
		changed = append(changed, "dismissed")
	}
	if _, err := tx.Exec(ctx, `
		insert into user_issue_state (login, issue_key, pinned, last_read_seq, dismissed, seq)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (login, issue_key) do update set
			pinned = excluded.pinned, last_read_seq = excluded.last_read_seq,
			dismissed = excluded.dismissed, seq = excluded.seq
	`, actor.ID, key, value.Pinned, value.LastReadSeq, encodedDismissed, value.Seq); err != nil {
		return userIssueState{}, model.Event{}, err
	}
	return value, projectOwner(project).event(
		"user_state.updated", actor, map[string]any{"login": actor.ID, "state": value, "changed": changed},
	), nil
}

type userAgentState struct {
	ClearedBefore *string `json:"cleared_before,omitempty"`
	ReadThrough   *string `json:"read_through,omitempty"`
	UnreadReplies int     `json:"unread_replies"`
	PinnedAt      *string `json:"pinned_at,omitempty"`
}

type userAgentStates map[string]userAgentState

const agentStateCutoffSkew = time.Minute

var userAgentStatesQuery = `
	with recursive` + unreadDirectRepliesCTE + `,
	unread as (
		select session_id, count(*)::int as unread from unread_direct_replies group by session_id
	),
	pinned as (
		select session_id, pinned_at from user_agent_pin
		where login = $1 and ($3::text is null or session_id = $3::text)
	)
	select coalesce(direct_marks.session_id, unread.session_id, pinned.session_id),
	       direct_marks.cleared_before, direct_marks.read_through,
	       coalesce(unread.unread, 0), pinned.pinned_at
	from direct_marks
	full join unread on unread.session_id = direct_marks.session_id
	full join pinned on pinned.session_id = coalesce(direct_marks.session_id, unread.session_id)
	order by 1
`

func (s *server) loadUserAgentStates(ctx context.Context, login string, sessionID *string) (userAgentStates, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, userAgentStatesQuery, unreadDirectRepliesArgs(login, sessionID)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := userAgentStates{}
	for rows.Next() {
		var session string
		var clearedBefore, readThrough, pinnedAt *time.Time
		var state userAgentState
		if err := rows.Scan(&session, &clearedBefore, &readThrough, &state.UnreadReplies, &pinnedAt); err != nil {
			return nil, err
		}
		state.ClearedBefore = timestampPtr(clearedBefore)
		state.ReadThrough = timestampPtr(readThrough)
		state.PinnedAt = timestampPtr(pinnedAt)
		states[session] = state
	}
	return states, rows.Err()
}

func (s *server) getUserAgentState(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	states, err := s.loadUserAgentStates(r.Context(), actor.ID, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, states)
}

func parseAgentStateCutoff(now time.Time, name string, value *string) (*time.Time, error) {
	if value == nil {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339, *value)
	if err != nil {
		return nil, errorf(apicode.InvalidState, "%s must be an RFC3339 timestamp", name)
	}
	if parsed.After(now.Add(agentStateCutoffSkew)) {
		return nil, errorf(apicode.InvalidState, "%s must not be in the future", name)
	}
	return &parsed, nil
}

type userAgentStateInput struct {
	ClearedBefore *string  `json:"cleared_before"`
	ReadThrough   *string  `json:"read_through"`
	ReadReplies   []string `json:"read_replies"`
	Pinned        *bool    `json:"pinned"`
}

const agentMarkEvent = "user_agent_state.updated"

func userAgentStateEvent(actor model.Actor, sessionID string) model.Event {
	return model.Event{
		Type:    agentMarkEvent,
		Actor:   actor,
		Payload: model.UserAgentStateEventPayload{Login: actor.ID, SessionID: sessionID},
	}
}

func (s *server) appendMarkEvent(ctx context.Context, tx pgx.Tx, event model.Event) (model.Event, error) {
	if event.Type != agentMarkEvent {
		return s.appendEvent(ctx, tx, event)
	}
	var appended model.Event
	err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		var err error
		store.QueueAsOwner(batch, store.OwnerRecordsAgentMarkEvent, func(batch *store.WriteBatch) {
			err = s.deps.Events.QueueAppend(batch, event, func(written model.Event) { appended = written })
		})
		return err
	})
	return appended, err
}

func (s *server) putUserAgentState(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input userAgentStateInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	write, err := parseUserAgentStateInput(s.clock().Now(), r.PathValue("session_id"), input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	state, err := s.writeUserAgentState(r.Context(), actor, r.PathValue("session_id"), write)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, state)
}

func (s *server) writeUserAgentState(ctx context.Context, actor model.Actor, sessionID string, write userAgentStateWrite) (userAgentState, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return userAgentState{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockPersonMarks(ctx, tx, model.CanonicalLogin(actor.ID), marksAlone); err != nil {
		return userAgentState{}, err
	}
	announce, err := s.writeUserAgentStateIn(ctx, tx, actor, sessionID, write)
	if err != nil {
		return userAgentState{}, err
	}
	if !announce {
		if err := tx.Rollback(ctx); err != nil {
			return userAgentState{}, err
		}
	} else {
		event, err := s.appendMarkEvent(ctx, tx, userAgentStateEvent(actor, sessionID))
		if err != nil {
			return userAgentState{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return userAgentState{}, err
		}
		s.publish(ctx, event)
	}
	states, err := s.loadUserAgentStates(ctx, actor.ID, &sessionID)
	if err != nil {
		return userAgentState{}, err
	}
	return states[sessionID], nil
}

type userAgentStateWrite struct {
	clearedBefore, readThrough *time.Time
	readReplies                []string
	pinned                     *bool
}

func parseUserAgentStateInput(now time.Time, sessionID string, input userAgentStateInput) (userAgentStateWrite, error) {
	if input.ClearedBefore == nil && input.ReadThrough == nil && len(input.ReadReplies) == 0 && input.Pinned == nil {
		return userAgentStateWrite{}, errorf(apicode.InvalidState,
			"cleared_before, read_through, read_replies or pinned is required")
	}
	clearedBefore, err := parseAgentStateCutoff(now, "cleared_before", input.ClearedBefore)
	if err != nil {
		return userAgentStateWrite{}, err
	}
	readThrough, err := parseAgentStateCutoff(now, "read_through", input.ReadThrough)
	if err != nil {
		return userAgentStateWrite{}, err
	}
	readReplies := make([]string, 0, len(input.ReadReplies))
	for _, id := range input.ReadReplies {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return userAgentStateWrite{}, errorf(apicode.InvalidState,
				"read_replies: %q is not a message id", id)
		}
		readReplies = append(readReplies, parsed.String())
	}
	slices.Sort(readReplies)
	if _, err := model.ParseRoute("session:" + sessionID); err != nil {
		return userAgentStateWrite{}, errorf(apicode.InvalidState,
			"session id %q is not one Dispatch can route", sessionID)
	}
	return userAgentStateWrite{clearedBefore: clearedBefore, readThrough: readThrough, readReplies: readReplies, pinned: input.Pinned}, nil
}

func (s *server) writeUserAgentStateIn(ctx context.Context, tx pgx.Tx, actor model.Actor, sessionID string, write userAgentStateWrite) (bool, error) {
	clearedBefore, readThrough, readReplies := write.clearedBefore, write.readThrough, write.readReplies
	announce := clearedBefore != nil || readThrough != nil || write.pinned != nil
	if clearedBefore != nil {
		if _, err := tx.Exec(ctx, `
			insert into user_agent_state (login, session_id, cleared_before)
			values ($1, $2, least($3::timestamptz, now()))
			on conflict (login, session_id) do update set cleared_before = excluded.cleared_before
		`, actor.ID, sessionID, *clearedBefore); err != nil {
			return false, err
		}
	}
	if readThrough != nil {
		if _, err := tx.Exec(ctx, `
			insert into user_agent_read (login, session_id, read_through)
			values ($1, $2, least($3::timestamptz, now()))
			on conflict (login, session_id) do update set
				read_through = greatest(user_agent_read.read_through, excluded.read_through)
		`, model.CanonicalLogin(actor.ID), sessionID, *readThrough); err != nil {
			return false, err
		}
	}
	if write.pinned != nil {
		pin := `delete from user_agent_pin where login = $1 and session_id = $2`
		if *write.pinned {
			pin = `
				insert into user_agent_pin (login, session_id, pinned_at)
				values ($1, $2, now())
				on conflict (login, session_id) do update set pinned_at = excluded.pinned_at
			`
		}
		if _, err := tx.Exec(ctx, pin, model.CanonicalLogin(actor.ID), sessionID); err != nil {
			return false, err
		}
	}
	if len(readReplies) > 0 {
		if err := refuseForeignReplies(ctx, tx, model.CanonicalLogin(actor.ID), sessionID, readReplies); err != nil {
			return false, err
		}
		inserted, err := tx.Exec(ctx, `
			insert into user_agent_reply_read (login, session_id, reply_id)
			select $1, $2, wanted.id
			from unnest($3::uuid[]) with ordinality as wanted(id, position)
			where not exists (
				select 1 from messages
				join user_agent_read on user_agent_read.login = $1 and user_agent_read.session_id = $2
				where messages.id = wanted.id and messages.created_at <= user_agent_read.read_through
			)
			order by wanted.position
			on conflict do nothing
		`, model.CanonicalLogin(actor.ID), sessionID, readReplies)
		if err != nil {
			return false, err
		}
		announce = announce || inserted.RowsAffected() > 0
	}
	if readThrough != nil {
		if _, err := tx.Exec(ctx, pruneAgentReplies,
			model.CanonicalLogin(actor.ID), []string{sessionID},
		); err != nil {
			return false, err
		}
	}
	return announce, nil
}

// refuseForeignReplies refuses the first of replies that the session did not write. A reply whose writer is hidden from
// the person counts only in their own conversation with that session, whoever wrote it, so the answer tells them no more
// than the conversation does.
func refuseForeignReplies(ctx context.Context, tx pgx.Tx, login, sessionID string, replies []string) error {
	type wantedReply struct {
		id     string
		author *model.Actor
	}
	rows, err := tx.Query(ctx, `
		select wanted.id::text, messages.author
		from unnest($1::uuid[]) with ordinality as wanted(id, position)
		left join messages on messages.id = wanted.id and messages.author->>'kind' = 'session'
		order by wanted.position
	`, replies)
	if err != nil {
		return fmt.Errorf("query the replies to mark as read: %w", err)
	}
	wanted, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (wantedReply, error) {
		var reply wantedReply
		err := row.Scan(&reply.id, &reply.author)
		return reply, err
	})
	if err != nil {
		return fmt.Errorf("read the replies to mark as read: %w", err)
	}
	var authors []model.Actor
	for _, reply := range wanted {
		if reply.author != nil {
			authors = append(authors, *reply.author)
		}
	}
	hides, err := hiddenActorsOf(ctx, tx, authors...)
	if err != nil {
		return err
	}
	var hidden, own []string
	for _, reply := range wanted {
		if reply.author != nil && hides(*reply.author) {
			hidden = append(hidden, reply.id)
		}
	}
	if len(hidden) != 0 {
		if own, err = repliesInOwnConversation(ctx, tx, login, sessionID, hidden); err != nil {
			return err
		}
	}
	for _, reply := range wanted {
		taken := reply.author != nil && reply.author.ID == sessionID
		if slices.Contains(hidden, reply.id) {
			taken = slices.Contains(own, reply.id)
		}
		if !taken {
			return errorf(apicode.InvalidState, "read_replies: %s is not a message session %s wrote", reply.id, sessionID)
		}
	}
	return nil
}

func repliesInOwnConversation(ctx context.Context, tx pgx.Tx, login, sessionID string, replies []string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		with recursive above as (
			select id as reply, in_reply_to, issue_key, target, author from messages where id = any($1::uuid[])
			union all
			select above.reply, m.in_reply_to, m.issue_key, m.target, m.author
			from above join messages m on m.id = above.in_reply_to
		)
		select reply::text from above
		where in_reply_to is null and issue_key is null and target = 'session:' || $2::text
		  and author->>'kind' = 'user' and lower(author->>'id') = $3
	`, replies, sessionID, login)
	if err != nil {
		return nil, fmt.Errorf("query the replies in the person's own conversation: %w", err)
	}
	own, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the replies in the person's own conversation: %w", err)
	}
	return own, nil
}

type personMarksLock int

const (
	marksAlone personMarksLock = iota
	marksBesideTheInbox
)

const personMarksLockNamespace int32 = 0x4D41524B

func lockPersonMarks(ctx context.Context, tx pgx.Tx, login string, mode personMarksLock) error {
	var err error
	if mode == marksBesideTheInbox {
		err = store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`, personMarksLockNamespace, login)
	} else {
		err = store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock($1, hashtext($2::text))`, personMarksLockNamespace, login)
	}
	if err != nil {
		return fmt.Errorf("take the person's marks lock: %w", err)
	}
	return nil
}

const pruneAgentReplies = `
	with locked as materialized (
		select user_agent_reply_read.reply_id
		from user_agent_reply_read, messages, user_agent_read
		where user_agent_reply_read.login = $1 and user_agent_reply_read.session_id = any($2::text[])
		  and user_agent_read.login = $1 and user_agent_read.session_id = user_agent_reply_read.session_id
		  and messages.id = user_agent_reply_read.reply_id
		  and messages.created_at <= user_agent_read.read_through
		order by user_agent_reply_read.reply_id
		for no key update of user_agent_reply_read
	)
	delete from user_agent_reply_read
	using locked
	where user_agent_reply_read.login = $1 and user_agent_reply_read.reply_id = locked.reply_id`
