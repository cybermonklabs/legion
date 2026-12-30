package weeklyred

import (
	"context"
	"io"
	"time"
)

type Key struct {
	Target, Configuration string
	Shard                 int
	Classname, Name       string
}

type Red struct {
	Key   Key
	RunID string
}

type Record struct{}

type State struct {
	Version int64
	Latest  time.Time
	Problem string
	Reds    map[Key]Red
}

func ReadRecord(string, time.Time, io.Reader) (Record, error) { return Record{}, nil }
func (*State) Apply(Record)                                   {}
func (*State) Clear(int64, []Red) bool                        { return false }

type Candidate struct{ Repo, Base, Tree string }
type Execution struct {
	Uncached, Executed bool
	Status             string
}
type Fix struct {
	Red        Red
	At         Key
	Base, Tree []Execution
}
type Proof struct {
	Candidate
	Version int64
	Fixes   []Fix
}
type Permit struct{ Fixes []Red }
type ReadFix func(context.Context, Candidate, int64) (Proof, error)

func Admit(context.Context, State, Candidate, time.Time, time.Duration, ReadFix) (Permit, error) {
	return Permit{}, nil
}
