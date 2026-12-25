package githubfake

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// Ancestry is the commit graph of one repository's history: which commit each commit's history
// holds, as GitHub's comparison answers it. The fake answers its comparisons of a told history
// from it, and a judge reads the same answers with Contains. It is safe for concurrent use.
type Ancestry struct {
	commits []historyCommit
	bySHA   map[string]int32

	memoMu   sync.Mutex
	memo     map[[2]int32]comparison
	memoHeld int
	walks    sync.Pool
}

type historyCommit struct {
	sha        string
	parents    []int32
	message    string
	at         time.Time
	generation int32
}

type comparison struct {
	mergeBase int32
	ahead     []int32
	behind    int
}

const (
	reachedBase uint8 = 1 << iota
	reachedHead
	reachedBoth = reachedBase | reachedHead
)

const (
	memoEntries = 1 << 16
	memoCommits = 1 << 22
)

type walk struct {
	flags   []uint8
	touched []int32
	queue   []int32
}

// NewAncestry is the commit graph of h's commits. A commit whose sha is no whole lowercase sha or
// repeats one before it is left out, as is a parent the history does not hold before its child.
func NewAncestry(h RepositoryHistory) *Ancestry {
	a := newAncestry(len(h.Commits))
	for _, commit := range h.Commits {
		if _, held := a.bySHA[commit.SHA]; held {
			continue
		}
		parents := slices.DeleteFunc(slices.Clone(commit.Parents), func(parent string) bool {
			_, held := a.bySHA[parent]
			return !held
		})
		_ = a.add(commit.SHA, parents, commit.Message, commit.At)
	}
	return a
}

// Contains answers whether commit is tip or a commit tip's history holds, as GitHub's comparison
// of tip...commit answers identical or behind. A sha the history does not hold is held by none.
func (a *Ancestry) Contains(tip, commit string) bool {
	from, held := a.bySHA[tip]
	to, alsoHeld := a.bySHA[commit]
	if !held || !alsoHeld {
		return false
	}
	return len(a.compare(from, to).ahead) == 0
}

func newAncestry(size int) *Ancestry {
	return &Ancestry{bySHA: make(map[string]int32, size), memo: map[[2]int32]comparison{}}
}

func (a *Ancestry) add(sha string, parents []string, message string, at time.Time) error {
	if !wholeSHA.MatchString(sha) {
		return fmt.Errorf("githubfake: the commit %q is no whole lowercase sha", sha)
	}
	if _, held := a.bySHA[sha]; held {
		return fmt.Errorf("githubfake: the commit %s is told twice", sha)
	}
	commit := historyCommit{sha: sha, parents: make([]int32, len(parents)), message: message, at: at, generation: 1}
	for i, parent := range parents {
		at, held := a.bySHA[parent]
		if !held {
			return fmt.Errorf("githubfake: the commit %s names the parent %s, which the history does not hold before it", sha, parent)
		}
		commit.parents[i] = at
		commit.generation = max(commit.generation, a.commits[at].generation+1)
	}
	a.bySHA[sha] = int32(len(a.commits))
	a.commits = append(a.commits, commit)
	return nil
}

func (a *Ancestry) compare(base, head int32) comparison {
	if base == head {
		return comparison{mergeBase: base}
	}
	key := [2]int32{base, head}
	a.memoMu.Lock()
	known, ok := a.memo[key]
	a.memoMu.Unlock()
	if ok {
		return known
	}
	found := a.walk(base, head)
	if len(found.ahead) <= memoCommits {
		a.memoMu.Lock()
		if len(a.memo) >= memoEntries || a.memoHeld+len(found.ahead) > memoCommits {
			clear(a.memo)
			a.memoHeld = 0
		}
		a.memo[key] = found
		a.memoHeld += len(found.ahead)
		a.memoMu.Unlock()
	}
	return found
}

func (a *Ancestry) walk(base, head int32) comparison {
	w, _ := a.walks.Get().(*walk)
	if w == nil {
		w = &walk{}
	}
	if len(w.flags) < len(a.commits) {
		w.flags = make([]uint8, len(a.commits))
	}
	defer func() {
		for _, at := range w.touched {
			w.flags[at] = 0
		}
		w.touched, w.queue = w.touched[:0], w.queue[:0]
		a.walks.Put(w)
	}()
	found := comparison{mergeBase: -1}
	open := 0
	paint := func(at int32, from uint8) {
		was := w.flags[at]
		now := was | from
		if was == now {
			return
		}
		w.flags[at] = now
		switch {
		case was == 0:
			w.touched = append(w.touched, at)
			a.push(w, at)
			if now != reachedBoth {
				open++
			}
		case now == reachedBoth:
			open--
		}
	}
	paint(base, reachedBase)
	paint(head, reachedHead)
	for len(w.queue) > 0 && open > 0 {
		at := a.pop(w)
		from := w.flags[at]
		switch from {
		case reachedBoth:
			if found.mergeBase < 0 {
				found.mergeBase = at
			}
		case reachedBase:
			open--
			found.behind++
		case reachedHead:
			open--
			found.ahead = append(found.ahead, at)
		}
		for _, parent := range a.commits[at].parents {
			paint(parent, from)
		}
	}
	if found.mergeBase < 0 && len(w.queue) > 0 {
		found.mergeBase = w.queue[0]
	}
	slices.Reverse(found.ahead)
	return found
}

func (a *Ancestry) before(x, y int32) bool {
	gx, gy := a.commits[x].generation, a.commits[y].generation
	return gx > gy || gx == gy && x > y
}

func (a *Ancestry) push(w *walk, at int32) {
	w.queue = append(w.queue, at)
	for k := len(w.queue) - 1; k > 0; {
		up := (k - 1) / 2
		if !a.before(w.queue[k], w.queue[up]) {
			break
		}
		w.queue[k], w.queue[up] = w.queue[up], w.queue[k]
		k = up
	}
}

func (a *Ancestry) pop(w *walk) int32 {
	top := w.queue[0]
	last := len(w.queue) - 1
	w.queue[0] = w.queue[last]
	w.queue = w.queue[:last]
	for k := 0; ; {
		best, left, right := k, 2*k+1, 2*k+2
		if left < last && a.before(w.queue[left], w.queue[best]) {
			best = left
		}
		if right < last && a.before(w.queue[right], w.queue[best]) {
			best = right
		}
		if best == k {
			return top
		}
		w.queue[k], w.queue[best] = w.queue[best], w.queue[k]
		k = best
	}
}
