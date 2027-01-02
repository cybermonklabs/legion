package searchkit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
)

type meaningRead struct {
	again  *meaningItem
	owners []string
	full   bool
}

func (item *meaningItem) again() *meaningItem {
	again := &meaningItem{kind: item.kind, arm: item.arm, project: item.project, projects: item.projects, copies: item.copies,
		cold: item.cold, filtered: item.filtered, whole: item.whole}
	if item.kind == meaningShortItem {
		again.kind, again.project, again.projects = meaningExactItem, "", item.reads()
	}
	return again
}

func (rows *meaningArmRows) noteRead(item *meaningItem, read []meaningRow, full bool) {
	if item.kind != meaningExactItem && item.kind != meaningKeptItem {
		rows.read = slices.DeleteFunc(rows.read, func(was meaningRead) bool {
			return (was.again.kind == meaningWalkItem || was.again.kind == meaningCodeItem) && was.again.project == item.project
		})
	}
	owners := make([]string, len(read))
	for at, row := range read {
		owners[at] = row.Owner
	}
	rows.read = append(rows.read, meaningRead{again: item.again(), owners: owners, full: full})
}

type meaningAnswerKey struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type meaningAnswerRows struct {
	raw  []json.RawMessage
	keys []meaningAnswerKey
}

func readMeaningAnswer(arm *meaningVectorArmKind, answer string) (meaningAnswerRows, error) {
	var read meaningAnswerRows
	if answer == "" {
		return read, nil
	}
	if err := json.Unmarshal([]byte(answer), &read.raw); err != nil {
		return read, fmt.Errorf("read the answer of the meaning arm %s: %w", arm.name, err)
	}
	read.keys = make([]meaningAnswerKey, len(read.raw))
	for at, raw := range read.raw {
		if err := json.Unmarshal(raw, &read.keys[at]); err != nil {
			return read, fmt.Errorf("read a hit of the meaning arm %s: %w", arm.name, err)
		}
	}
	return read, nil
}

func (q *meaningQueue) screenForCaller(ctx context.Context, tx pgx.Tx) error {
	if !callerScreens(tx) {
		return nil
	}
	seen := map[meaningAnswerKey]bool{}
	dropped := 0
	for rounds := 1; ; rounds++ {
		asked, err := q.unscreened(seen)
		if err != nil {
			return err
		}
		kinds, ids := make([]string, len(asked)), make([]string, len(asked))
		for at, key := range asked {
			kinds[at], ids[at] = key.Kind, key.ID
		}
		sees, err := callerSeesKeys(ctx, tx, kinds, ids)
		if err != nil {
			return err
		}
		for at := range sees {
			sees[at] = true
		}
		for at, key := range asked {
			seen[key] = sees[at]
		}
		lost, err := q.hiddenOwners(seen)
		if err != nil {
			return err
		}
		if len(lost) == 0 {
			noteCallerScreen(ctx, "meaning", rounds, dropped)
			return q.keepSeenAnswers(seen)
		}
		for _, owners := range lost {
			dropped += len(owners)
		}
		if err := q.again(ctx, tx, lost); err != nil {
			return err
		}
	}
}

func (q *meaningQueue) unscreened(seen map[meaningAnswerKey]bool) ([]meaningAnswerKey, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	asked := map[meaningAnswerKey]bool{}
	var keys []meaningAnswerKey
	for _, arm := range q.arms {
		rows := q.rows[arm]
		if rows == nil {
			continue
		}
		read, err := readMeaningAnswer(arm, rows.answer)
		if err != nil {
			return nil, err
		}
		for _, key := range read.keys {
			if _, known := seen[key]; !known && !asked[key] {
				asked[key] = true
				keys = append(keys, key)
			}
		}
	}
	return keys, nil
}

func (q *meaningQueue) hiddenOwners(seen map[meaningAnswerKey]bool) (map[*meaningVectorArmKind][]string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	lost := map[*meaningVectorArmKind][]string{}
	for _, arm := range q.arms {
		rows := q.rows[arm]
		if rows == nil {
			continue
		}
		read, err := readMeaningAnswer(arm, rows.answer)
		if err != nil {
			return nil, err
		}
		for _, key := range read.keys {
			if !seen[key] && !slices.Contains(q.without[arm], key.ID) && !slices.Contains(lost[arm], key.ID) {
				lost[arm] = append(lost[arm], key.ID)
			}
		}
	}
	return lost, nil
}

func (q *meaningQueue) keepSeenAnswers(seen map[meaningAnswerKey]bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, arm := range q.arms {
		rows := q.rows[arm]
		if rows == nil {
			continue
		}
		read, err := readMeaningAnswer(arm, rows.answer)
		if err != nil {
			return err
		}
		kept := make([]json.RawMessage, 0, len(read.raw))
		for at, raw := range read.raw {
			if seen[read.keys[at]] {
				kept = append(kept, raw)
			}
		}
		if len(kept) == len(read.raw) {
			continue
		}
		answer, err := json.Marshal(kept)
		if err != nil {
			return err
		}
		rows.answer = string(answer)
	}
	return nil
}

func (q *meaningQueue) again(ctx context.Context, tx pgx.Tx, lost map[*meaningVectorArmKind][]string) error {
	q.mu.Lock()
	if q.without == nil {
		q.without = map[*meaningVectorArmKind][]string{}
	}
	q.redo = map[*meaningVectorArmKind]bool{}
	for _, arm := range slices.SortedFunc(maps.Keys(lost), func(a, b *meaningVectorArmKind) int { return a.search - b.search }) {
		owners := lost[arm]
		gone := make(map[string]bool, len(owners))
		for _, owner := range owners {
			gone[owner] = true
		}
		hidden := func(row meaningRow) bool { return gone[row.Owner] }
		q.without[arm] = append(q.without[arm], owners...)
		q.redo[arm] = true
		rows := q.rows[arm]
		rows.answer = ""
		for project, walked := range rows.walks {
			rows.walks[project] = slices.DeleteFunc(walked, hidden)
		}
		rows.exact = slices.DeleteFunc(rows.exact, hidden)
		var stay []meaningRead
		for _, read := range rows.read {
			if read.full && slices.ContainsFunc(read.owners, func(owner string) bool { return gone[owner] }) {
				q.queue(read.again)
				continue
			}
			stay = append(stay, read)
		}
		rows.read = stay
	}
	q.merged = false
	q.changed.Broadcast()
	q.mu.Unlock()
	state := &meaningConnState{role: meaningConn0}
	err := q.serve(ctx, tx, state)
	if state.lowered && err == nil {
		_, err = tx.Exec(ctx, "select set_config('lock_timeout', $1, true)", state.lockTimeout)
	}
	q.mu.Lock()
	q.redo = nil
	q.mu.Unlock()
	return err
}
