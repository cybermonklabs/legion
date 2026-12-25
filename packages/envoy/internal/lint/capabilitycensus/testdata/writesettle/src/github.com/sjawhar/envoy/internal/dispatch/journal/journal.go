// Package journal keeps a file of the steps a check met, through helpers whose only effect is a
// call outside the module whose error they drop: no summary keeps such a helper, so its call
// reaches the walk of the capability route's writes only where the summary of the function that
// runs it says so.
package journal

import "os"

// Note writes key through a literal its body holds and calls through a local.
func Note(key string) {
	write := func(name string) { _ = os.WriteFile(name, []byte(key), 0o600) }
	write("steps.journal")
}

// Drop removes the journal through a local that holds os.Remove.
func Drop() error {
	remove := os.Remove
	return remove("steps.journal")
}

// Journal writes through the function its write field holds, which New stores.
type Journal struct {
	write func(name string, data []byte, mode os.FileMode) error
}

// New is a journal that writes through os.WriteFile.
func New() Journal {
	return Journal{write: os.WriteFile}
}

// Mark writes key through j's write field.
func (j Journal) Mark(key string) error {
	return j.write("steps.marks", []byte(key), 0o600)
}

// Sink takes the key of each step a check met.
type Sink interface {
	Take(key string)
}

// fileSink is the journal's one sink, whose Take only writes a file.
type fileSink struct{}

func (fileSink) Take(key string) {
	_ = os.WriteFile("steps.sink", []byte(key), 0o600)
}

// Open is the journal's sink.
func Open() Sink {
	return fileSink{}
}

// marker marks a step by a method of an unexported name, which only this package's types have.
type marker interface {
	mark(key string)
}

// fileMarker is the one type with a mark, which writes a file and nothing else.
type fileMarker struct{}

func (fileMarker) mark(key string) {
	_ = os.WriteFile("steps.marked", []byte(key), 0o600)
}

// MarkStep marks key where m, of any type, is a marker.
func MarkStep(m any, key string) {
	if each, ok := m.(marker); ok {
		each.mark(key)
	}
}

// syncer is what Flush syncs: a value of a type outside the module, an *os.File.
type syncer interface {
	Sync() error
}

// Flush syncs f through syncer.
func Flush(f *os.File) error {
	var each syncer = f
	return each.Sync()
}

// Clock ticks once a step is judged. No code of the program makes a value of it: only main
// would wire one in.
type Clock interface {
	Tick()
}

// Wait ticks c.
func Wait(c Clock) {
	c.Tick()
}

// Pacer paces the steps. No code of the program makes a value of it: main hands Pace a
// filePacer, which the census table names among its implementers.
type Pacer interface {
	Pace()
	Done() error
}

// filePacer paces by writing a file, and is done once the file is gone.
type filePacer struct{}

func (filePacer) Pace() {
	_ = os.WriteFile("steps.paced", nil, 0o600)
}

func (filePacer) Done() error {
	return os.Remove("steps.paced")
}

// Pace paces p.
func Pace(p Pacer) {
	p.Pace()
}
