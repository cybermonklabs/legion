package docs

import (
	"slices"

	"github.com/reearth/ygo/persistence"
)

type cursorCheckpoint struct {
	cursor  *roomCursor
	through int64
	above   []int64
}

type roomLoadCheckpoint struct {
	load     *roomLoad
	appended []int64
	instance *roomInstance
	cursor   cursorCheckpoint
}

type ledgerCursorCheckpoint struct {
	cursors []cursorCheckpoint
	loads   []roomLoadCheckpoint
}

func checkpointCursor(cursor *roomCursor) cursorCheckpoint {
	if cursor == nil {
		return cursorCheckpoint{}
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return cursorCheckpoint{cursor: cursor, through: cursor.through, above: slices.Clone(cursor.above)}
}

func (saved cursorCheckpoint) restore() {
	if saved.cursor == nil {
		return
	}
	saved.cursor.mu.Lock()
	saved.cursor.through, saved.cursor.above = saved.through, saved.above
	saved.cursor.mu.Unlock()
}

func checkpointRoomLoad(load *roomLoad) roomLoadCheckpoint {
	if load == nil {
		return roomLoadCheckpoint{}
	}
	load.mu.Lock()
	defer load.mu.Unlock()
	saved := roomLoadCheckpoint{
		load:     load,
		appended: slices.Clone(load.appended),
		instance: load.instance,
	}
	if load.instance != nil {
		saved.cursor = checkpointCursor(&load.instance.cursor)
	}
	return saved
}

func (saved roomLoadCheckpoint) restore() {
	if saved.load == nil {
		return
	}
	saved.load.mu.Lock()
	defer saved.load.mu.Unlock()
	if saved.load.instance == nil {
		saved.load.appended = slices.Clone(saved.appended)
		return
	}
	if saved.instance == saved.load.instance {
		saved.cursor.restore()
		return
	}
	// The concurrent load finished and folded load.appended into load.instance.cursor between
	// takeRoomCursors and commit failure; rebuild that cursor from load.head and the pre-commit
	// appended versions, since this transaction held the room's advisory lock throughout.
	saved.load.instance.cursor.mu.Lock()
	saved.load.instance.cursor.through = saved.load.head
	saved.load.instance.cursor.above = nil
	saved.load.instance.cursor.mu.Unlock()
	for _, version := range saved.appended {
		advanceRoomCursor(&saved.load.instance.cursor, persistence.Version(version))
	}
}

func (saved ledgerCursorCheckpoint) restore() {
	for _, cursor := range saved.cursors {
		cursor.restore()
	}
	for _, load := range saved.loads {
		load.restore()
	}
}

func (l *Ledger) checkpointCursors() ledgerCursorCheckpoint {
	var saved ledgerCursorCheckpoint
	for _, room := range l.order {
		saved.keepCursor(l.live[room].point.cursor)
		if live := l.service.srv.GetDoc(room); live != nil {
			saved.keepCursor(l.service.cursorOf(live))
		}
		if loading, ok := l.service.roomLoads.Load(room); ok {
			saved.keepLoad(loading.(*roomLoad))
		}
	}
	for _, flush := range l.flushes {
		saved.keepCursor(flush.cursor)
	}
	return saved
}

func (saved *ledgerCursorCheckpoint) keepCursor(cursor *roomCursor) {
	if cursor != nil && !slices.ContainsFunc(saved.cursors, func(prior cursorCheckpoint) bool { return prior.cursor == cursor }) {
		saved.cursors = append(saved.cursors, checkpointCursor(cursor))
	}
}

func (saved *ledgerCursorCheckpoint) keepLoad(load *roomLoad) {
	if !slices.ContainsFunc(saved.loads, func(prior roomLoadCheckpoint) bool { return prior.load == load }) {
		saved.loads = append(saved.loads, checkpointRoomLoad(load))
	}
}
