// Package mergebotstore holds the server's own statements, a reader's, and one that takes neither form.
package mergebotstore // want `^batchreads: Store.StartStaging of internal/dispatch/mergebot/mergebotstore/staging.go, which batchreads.Server names, sends no statement` `^batchreads: Store.QueueReadsAfter of internal/dispatch/mergebot/mergebotstore/store.go` `^batchreads: StagingModeTx of internal/dispatch/mergebot/mergebotstore/tells.go`

const admitted = "<admitted>"

type Store struct{}

func (s *Store) RecordGroup(exec func(string, ...any)) {
	exec("insert into merge_bot_groups (repo) values ($1)") // allowed: the server's own write
}

func (s *Store) LastGroup(query func(string, ...any)) {
	query("select id from merge_bot_groups where repo = $1 order by judgement desc limit 1") // allowed: the server's own read
}

func (s *Store) DayGroups(query func(string, ...any)) {
	query("select id from merge_bot_groups where repo = $1" + admitted + " order by judgement") // allowed: it holds its reader's condition
}

func (s *Store) NewestGroup(query func(string, ...any)) {
	query("select id from merge_bot_groups where repo = $1 limit 1") // want `^batchreads: Store.NewestGroup reads`
}
