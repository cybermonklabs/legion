package ports

import (
	"iter"
	"time"
)

type ChangeKind uint8

const (
	OtherChange ChangeKind = iota
	PullRequestChange
	RunChange
	RunJobChange
	SettingsChange
	IssueFactsChange
	IssueFilingsChange
)

type Change struct {
	Kind       ChangeKind
	Repo, Ref  string
	TOld, TNew *time.Time
}

type ChangeCursor struct {
	Seq    int64
	At     *time.Time
	ReadAt time.Time
}

type ChangePage interface {
	Len() int
	All() iter.Seq[Change]
	Through(ChangeCursor, int, time.Time) ChangeCursor
}
