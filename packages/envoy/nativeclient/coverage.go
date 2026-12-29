package nativeclient

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// coverageWord says that mail of a project may be missing from since to until. Without a project nobody can say which
// one it is, and without times the record of what is missing was lost.
type coverageWord struct {
	project      string
	since, until time.Time
}

// coverage keeps from when mail was not copied for this session, until a list under its own rights copies it again.
// A loss is open under its project, and under "" where the service gives no name.
type coverage struct {
	bound time.Time
	open  map[string]time.Time
	heard native.SessionListBase
	words []coverageWord
	given int
}

type coverageRecord struct {
	Open map[string]int64 `json:"open"`
}

func newCoverage(bound time.Time, record string) *coverage {
	c := &coverage{bound: bound, open: map[string]time.Time{}}
	if record == "" {
		return c
	}
	var saved coverageRecord
	if err := json.Unmarshal([]byte(record), &saved); err != nil {
		c.words = []coverageWord{{}}
		return c
	}
	for project, since := range saved.Open {
		c.open[project] = time.UnixMilli(since).UTC()
	}
	return c
}

// isConfirmed takes a later start for the losses that are still to be heard. One that is open keeps its own: mail can
// have been missing from there on, whatever a heartbeat confirms since.
func (c *coverage) isConfirmed(sent time.Time) {
	if sent.After(c.bound) {
		c.bound = sent
	}
}

func (c *coverage) isChanged(list native.SessionListBase, lacks *native.SessionListLacks, projects []string, ownRights bool, now time.Time) {
	if list == c.heard {
		return
	}
	c.heard = list
	c.misses(lacks)
	if ownRights {
		c.closes(projects, now)
	}
}

func (c *coverage) hasNoList(lacks *native.SessionListLacks) { c.misses(lacks) }

func (c *coverage) isStored(projects []string, now time.Time) { c.closes(projects, now) }

func (c *coverage) misses(lacks *native.SessionListLacks) {
	if lacks == nil {
		return
	}
	names := slices.Clone(lacks.Projects)
	if lacks.Others {
		names = append(names, "")
	}
	for _, project := range names {
		if _, isOpen := c.open[project]; !isOpen {
			c.open[project] = c.bound
		}
	}
}

func (c *coverage) closes(projects []string, now time.Time) {
	for _, project := range slices.Sorted(maps.Keys(c.open)) {
		if project == "" || slices.Contains(projects, project) {
			c.tells(coverageWord{project, c.open[project], now})
			delete(c.open, project)
		}
	}
}

func (c *coverage) tells(word coverageWord) {
	for i := c.given; i < len(c.words); i++ {
		if w := &c.words[i]; w.project == word.project && !w.until.IsZero() {
			w.until = word.until
			return
		}
	}
	c.words = append(c.words, word)
}

// gives is what the host saves in the same write as the list, so that a crash leaves the loss either in this record or
// to be heard again on the older list.
func (c *coverage) gives() (record string, words []coverageWord) {
	saved := coverageRecord{Open: map[string]int64{}}
	for project, since := range c.open {
		saved.Open[project] = since.UnixMilli()
	}
	text, err := json.Marshal(saved)
	if err != nil {
		panic(err)
	}
	c.given = len(c.words)
	return string(text), slices.Clone(c.words)
}

func (c *coverage) isSaved() { c.words, c.given = c.words[c.given:], 0 }

func (c *coverage) isPutOff() { c.given = 0 }
