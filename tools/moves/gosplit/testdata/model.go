// Package model is the file the tests of split.go and join.go split: its table, testdata/table,
// gives each run of its declarations to a part file, or keeps it in the skeleton.
package model

import (
	_ "embed"
	"errors"
	"fmt"
	str "strings"

	"example.org/other"

	"example.com/m/lib"
)

// Version comes before the first start, so the skeleton keeps it.
const Version = "1"

// Ask is one ask.
type Ask struct {
	ID    string
	Title string
}

// Trimmed is the ask's title, trimmed.
func (a *Ask) Trimmed() string {
	return str.TrimSpace(a.Title)
}

// The states of an ask.
const (
	AskOpen   = "open"
	AskClosed = "closed"
)

// Describe names an ask through a local variable that has an import's name.
func Describe(a Ask) string {
	fmt := a
	return fmt.ID + ": " + fmt.Title
}

// Task is one task.
type Task struct {
	Name string
}

// ErrNoTask is the error of a missing task.
var ErrNoTask = errors.New("no task")

// Keep stays in the skeleton: its run is the part "-".
func Keep() string {
	return fmt.Sprint(Version)
}

// Label names a task with the other module's name and the local prefix.
func Label(t Task) string {
	return other.Name() + lib.Prefix + t.Name
}

// Close closes an ask.
func Close(a *Ask) {
	a.Title = AskClosed
}
