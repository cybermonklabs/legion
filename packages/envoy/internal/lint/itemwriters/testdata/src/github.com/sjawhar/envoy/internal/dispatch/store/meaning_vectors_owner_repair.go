package store

// repairQueue names a repair queue's table at run time.
type repairQueue struct{ table string }

// observeRepairs stamps the first sight of a repair queue's rows, whose table it names at run time.
func observeRepairs(exec func(string, ...any), queue repairQueue) {
	exec(`update ` + queue.table + ` set seen_at = clock_timestamp()`) // allowed: a writer itemwriters.ItemRowWriters names, of a table the rule cannot read
}
