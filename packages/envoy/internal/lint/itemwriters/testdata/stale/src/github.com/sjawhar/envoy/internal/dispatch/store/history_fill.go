package store

type historyFiller struct{}

func (f *historyFiller) step(exec func(string, ...any), table string) {
	exec(`update ` + table + ` set done = true`)
}

func (f *historyFiller) failed(exec func(string, ...any), table string) {
	exec(`update ` + table + ` set rest_until = now()`)
}
