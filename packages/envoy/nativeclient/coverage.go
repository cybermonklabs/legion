package nativeclient

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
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
	settles   []string
	losses    []coverageWord
}

type coverage struct {
	lostProjects
	bound   time.Time
	open    map[string]time.Time
	heard   native.SessionListBase
	answers []coverageAnswer
	words   []coverageWord
}

type coverageRecord struct {
	Open     map[string]int64   `json:"open"`
	Gone     []string           `json:"gone,omitempty"`
	Projects []string           `json:"projects,omitempty"`
	Removals map[string]removal `json:"removals,omitempty"`
}

func newCoverage(bound time.Time, record string) *coverage {
	c := &coverage{lostProjects: newLostProjects(coverageRecord{}), bound: bound, open: map[string]time.Time{}}
	if record == "" {
		return c
	}
	var saved coverageRecord
	if err := json.Unmarshal([]byte(record), &saved); err != nil {
		c.words = []coverageWord{{}}
		return c
	}
	c.lostProjects = newLostProjects(saved)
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

func (c *coverage) isStored(answer, call uint64, list native.SessionListBase, projects []string, now time.Time) {
	a := coverageAnswer{answer: answer, projects: projects, ownRights: true, at: now}
	if call > c.signedBy && len(c.signed) > 0 {
		a.settles, c.freshAt = slices.Clone(c.signed), listNumber{list.LogID, list.ListSeq}
	}
	c.adopts(list, a)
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

func (c *coverage) gives(answer uint64, now time.Time) (record string, words []coverageWord) {
	through := 0
	for through < len(c.answers) && c.answers[through].answer <= answer {
		through++
	}
	for _, a := range c.answers[:through] {
		c.misses(a)
		if a.ownRights {
			c.last = slices.Clone(a.projects)
			c.closes(a.projects, a.at)
		}
		c.settles(a.settles, a.projects, a.at)
		for _, l := range a.losses {
			c.isLost(l.project, l.since)
		}
	}
	c.answers, c.isUnsaved = c.answers[through:], false
	c.forgetsRemovals(now)
	saved := coverageRecord{Open: map[string]int64{}, Gone: slices.Sorted(maps.Keys(c.gone)), Projects: c.last, Removals: c.removals}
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
		if project == "" || names(projects, project) && !c.isUnsettled(project) {
			c.comesBack(project, c.open[project], now)
		}
	}
}

func (c *coverage) tells(word coverageWord) {
	at := slices.IndexFunc(c.words, func(w coverageWord) bool { return w.project == word.project && !w.until.IsZero() })
	if at < 0 || word.until.IsZero() {
		c.words = append(c.words, word)
		return
	}
	if was := c.words[at].since; was.Before(word.since) {
		word.since = was
	}
	c.words = append(slices.Delete(c.words, at, at+1), word)
}
