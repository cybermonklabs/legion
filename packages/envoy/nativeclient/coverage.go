package nativeclient

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type coverageWord struct {
	project      string
	since, until time.Time
}

type coverageAnswer struct {
	answer    uint64
	lacks     *native.SessionListLacks
	projects  []string
	ownRights bool
	bound, at time.Time
}

type coverage struct {
	bound   time.Time
	open    map[string]time.Time
	heard   native.SessionListBase
	answers []coverageAnswer
	words   []coverageWord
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

func (c *coverage) isConfirmed(sent time.Time) {
	if sent.After(c.bound) {
		c.bound = sent
	}
}

func (c *coverage) isChanged(answer uint64, list native.SessionListBase, lacks *native.SessionListLacks, projects []string, ownRights bool, now time.Time) {
	c.adopts(list, coverageAnswer{answer: answer, lacks: lacks, projects: projects, ownRights: ownRights, at: now})
}

func (c *coverage) isStored(answer uint64, list native.SessionListBase, projects []string, now time.Time) {
	c.adopts(list, coverageAnswer{answer: answer, projects: projects, ownRights: true, at: now})
}

func (c *coverage) hasNoList(answer uint64, lacks *native.SessionListLacks) {
	if lacks != nil {
		c.hears(coverageAnswer{answer: answer, lacks: lacks})
	}
}

func (c *coverage) adopts(list native.SessionListBase, a coverageAnswer) {
	if list == c.heard {
		a.lacks, a.ownRights = nil, false
	}
	c.heard = list
	c.hears(a)
}

func (c *coverage) hears(a coverageAnswer) {
	a.bound = c.bound
	c.answers = append(c.answers, a)
}

func (c *coverage) waits() bool { return len(c.answers) > 0 }

func (c *coverage) gives(answer uint64) (record string, words []coverageWord) {
	through := 0
	for through < len(c.answers) && c.answers[through].answer <= answer {
		through++
	}
	for _, a := range c.answers[:through] {
		c.misses(a)
		if a.ownRights {
			c.closes(a.projects, a.at)
		}
	}
	c.answers = c.answers[through:]
	saved := coverageRecord{Open: map[string]int64{}}
	for project, since := range c.open {
		saved.Open[project] = since.UnixMilli()
	}
	text, err := json.Marshal(saved)
	if err != nil {
		panic(err)
	}
	words, c.words = c.words, nil
	return string(text), words
}

func (c *coverage) misses(a coverageAnswer) {
	if a.lacks == nil {
		return
	}
	names := slices.Clone(a.lacks.Projects)
	if a.lacks.Others {
		names = append(names, "")
	}
	for _, project := range names {
		if _, isOpen := c.open[project]; !isOpen {
			c.open[project] = a.bound
		}
	}
}

func (c *coverage) closes(projects []string, now time.Time) {
	for _, project := range slices.Sorted(maps.Keys(c.open)) {
		if project == "" || len(projects) == 0 || slices.Contains(projects, project) {
			c.tells(coverageWord{project, c.open[project], now})
			delete(c.open, project)
		}
	}
}

func (c *coverage) tells(word coverageWord) {
	at := slices.IndexFunc(c.words, func(w coverageWord) bool { return w.project == word.project && !w.until.IsZero() })
	if at < 0 {
		c.words = append(c.words, word)
		return
	}
	c.words[at].until = word.until
}
