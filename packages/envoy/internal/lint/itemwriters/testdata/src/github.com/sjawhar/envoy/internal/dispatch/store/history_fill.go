package store

// historyFiller is a history fill's walk, whose progress row's table it names at run time.
type historyFiller struct{}

// step advances the fill's progress row after a range.
func (f *historyFiller) step(exec func(string, ...any), table string) {
	exec(`update ` + table + ` set cursor = $1, done = $2`) // allowed: a writer itemwriters.ItemRowWriters names, of a table the rule cannot read
}

// failed records a failed range's rest on the fill's progress row.
func (f *historyFiller) failed(exec func(string, ...any), entity string) {
	exec(`update ` + historyFillTable(entity) + ` set rest_until = $1`) // allowed: a writer itemwriters.ItemRowWriters names, of a table the rule cannot read
}

func historyFillTable(entity string) string { return "public." + entity + "_history_fill" }
