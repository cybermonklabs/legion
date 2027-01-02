package editorengine

import "time"

// Timing says where the time of one call went: Wait until an instance was idle, Run in it, and of
// Run, In until the editor's code began and Out after it had its answer.
type Timing struct{ Wait, Run, In, Out time.Duration }

// Line is a function of the editor's code and how often the profiler found V8 in it.
type Line struct {
	Name string
	Row  int
	Own  int
	All  int
}
