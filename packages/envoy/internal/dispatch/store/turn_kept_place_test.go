//go:build testhooks

package store

import "testing"

type placeLine struct {
	*testing.T
	queue *turnQueue
	issue turnLock
}

func (l *placeLine) write() *turn { return l.queue.join(nil, 0, nil) }

func (l *placeLine) requireTurn(what string, w *turn, want bool, documents ...string) {
	l.Helper()
	if got := l.tries(w, documents...); got != want {
		l.Fatalf("%s gets its turn: %t, want %t", what, got, want)
	}
}

func (l *placeLine) tries(w *turn, documents ...string) bool {
	if w.state == turnWaiting && !l.queue.claimKnown(w, false) {
		return false
	}
	locks := make([]turnLock, len(documents))
	for index, document := range documents {
		locks[index] = turnLock{owner: l.issue.owner, load: document}
	}
	if !l.queue.claim(w, []turnLock{l.issue}, turnExclusive, true, 0) || len(locks) > 0 && !l.queue.claim(w, locks, turnExclusive, false, 1) {
		l.queue.giveBack(w)
		return false
	}
	l.queue.grant(w)
	return true
}

func (l *placeLine) overtaken(w *turn, documents ...string) *turn {
	l.Helper()
	l.requireTurn("the overtaken attempt", w, true, documents...)
	if !l.queue.keepPlace(w) {
		l.Fatal("the overtaken attempt keeps no place")
	}
	return w
}

func (l *placeLine) loads(owner Owner, number uint64, document string) *turn {
	l.Helper()
	w := l.queue.join(nil, number, &TurnLoad{Owner: owner, Key: document})
	if !l.queue.claimKnown(w, false) {
		l.Fatalf("the write may not load %q", document)
	}
	l.queue.startLoad(w)
	return w
}

func (l *placeLine) requireClaim(what string, w *turn, issue Owner, mode turnMode) {
	l.Helper()
	if !l.queue.claim(w, []turnLock{{owner: issue}}, mode, true, 0) {
		l.Fatalf("%s may not lock %s", what, issue.Key)
	}
}

func (l *placeLine) requireRepeat(repeat, place *turn, documents ...string) {
	l.Helper()
	l.requireTurn("the repeat", repeat, true, documents...)
	l.queue.end(place)
}

func (l *placeLine) readsItsDocuments(w *turn) {
	l.queue.hold(w)
	l.queue.end(w)
	l.queue.leaveOwners(w)
}

func (l *placeLine) requireComment(when string) {
	l.Helper()
	comment := l.write()
	l.requireTurn("a comment on the issue "+when, comment, true)
	l.queue.end(comment)
}

func TestAKeptPlaceHoldsItsDocumentsAlwaysAndItsOwnerWhileNothingReadsThem(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		play func(l *placeLine)
	}{
		{"the repeat loads its document again", func(l *placeLine) {
			place := l.overtaken(l.write(), "one")
			repeat, edit := l.loads(l.issue.owner, place.number, "one"), l.write()
			l.requireComment("while the repeat loads")
			l.requireTurn("a later edit of the document while the repeat loads it", edit, false, "one")
			l.queue.giveBack(repeat)
			l.requireTurn("the later edit before the repeat", edit, false, "one")
			l.requireRepeat(repeat, place, "one")
			l.queue.end(repeat)
			l.requireTurn("the later edit", edit, true, "one")
			l.queue.end(edit)
		}},
		{"an earlier write reads the first of its documents", func(l *placeLine) {
			earlier := l.write()
			place := l.overtaken(l.write(), "one", "two")
			l.requireTurn("the earlier write", earlier, true, "one")
			l.readsItsDocuments(earlier)
			repeat, edit := l.queue.join(nil, place.number, nil), l.write()
			l.requireTurn("the repeat while the earlier write reads the first document", repeat, false, "one", "two")
			l.requireComment("while the earlier write reads")
			l.requireTurn("a later edit of the second document", edit, false, "two")
			l.queue.release(earlier)
			l.requireTurn("the later edit before the repeat", edit, false, "two")
			l.requireRepeat(repeat, place, "one", "two")
			l.queue.end(repeat)
			l.requireTurn("the later edit", edit, true, "two")
			l.queue.end(edit)
		}},
		{"an earlier edit of its document waits for the read of another one", func(l *placeLine) {
			reader, edit := l.write(), l.write()
			place := l.overtaken(l.write(), "two")
			l.requireTurn("the write that reads", reader, true, "one")
			l.readsItsDocuments(reader)
			l.requireTurn("the earlier edit", edit, false, "one", "two")
			repeat := l.queue.join(nil, place.number, nil)
			l.requireTurn("the repeat behind the earlier edit", repeat, false, "two")
			l.requireComment("while both wait for the read")
			l.queue.release(reader)
			l.requireTurn("the earlier edit after the read", edit, true, "one", "two")
			l.queue.end(edit)
			l.requireRepeat(repeat, place, "two")
			l.queue.end(repeat)
		}},
		{"the repeat needs one document less", func(l *placeLine) {
			place := l.overtaken(l.write(), "one", "two")
			repeat, edit := l.loads(l.issue.owner, place.number, "one"), l.write()
			l.requireTurn("a later edit of the document that the repeat no longer needs", edit, false, "two")
			l.queue.giveBack(repeat)
			l.requireRepeat(repeat, place, "one")
			l.readsItsDocuments(repeat)
			l.requireTurn("the later edit while the repeat reads its own document", edit, true, "two")
			l.queue.release(repeat)
			l.queue.end(edit)
		}},
		{"the repeat ends in its load", func(l *placeLine) {
			place := l.overtaken(l.write(), "one")
			repeat, edit := l.loads(l.issue.owner, place.number, "one"), l.write()
			l.queue.end(repeat)
			if len(l.queue.loads) != 0 {
				l.Errorf("%d documents still load, want none", len(l.queue.loads))
			}
			l.requireTurn("a later edit while the step keeps its place", edit, false, "one")
			l.queue.end(place)
			l.requireTurn("the later edit once the step has ended", edit, true, "one")
			l.queue.end(edit)
		}},
		{"a document of another issue loads", func(l *placeLine) {
			place := l.overtaken(l.write(), "one")
			load := l.loads(turnIssues(2)[1], 0, "elsewhere")
			comment := l.write()
			l.requireTurn("a comment on the issue before the repeat", comment, false)
			repeat := l.queue.join(nil, place.number, nil)
			l.requireRepeat(repeat, place, "one")
			l.queue.end(repeat)
			l.requireTurn("the comment", comment, true)
			l.queue.end(comment)
			l.queue.end(load)
		}},
		{"a step of the server comes while the repeat loads", func(l *placeLine) {
			place := l.overtaken(l.write(), "one")
			repeat, step := l.loads(l.issue.owner, place.number, "one"), l.write()
			step.step = true
			if !l.queue.claim(step, []turnLock{l.issue}, turnExclusive, true, 0) {
				l.Fatal("the step may not lock the issue while the repeat loads")
			}
			l.queue.noteFound(step, turnLock{rows: true})
			l.queue.giveBack(step)
			if !l.queue.order().mayGo(step) {
				l.Error("the step that found a row busy may not try again while the repeat loads")
			}
			l.queue.giveBack(repeat)
			l.requireTurn("the step before the repeat", step, false)
			l.requireRepeat(repeat, place, "one")
			l.queue.end(repeat)
			l.requireTurn("the step", step, true)
			l.queue.end(step)
		}},
		{"a step that shares an issue with the place waits for a busy one", func(l *placeLine) {
			issues := turnIssues(3)
			busy, alone, shared := issues[0], issues[1], issues[2]
			place := l.write()
			l.requireClaim("the overtaken attempt", place, shared, turnShared)
			l.queue.grant(place)
			if !l.queue.keepPlace(place) {
				l.Fatal("the overtaken attempt keeps no place")
			}
			step := l.write()
			step.step = true
			l.requireClaim("the step", step, alone, turnExclusive)
			l.requireClaim("the step", step, shared, turnShared)
			l.requireClaim("the step", step, busy, turnExclusive)
			l.queue.noteFound(step, turnLock{owner: busy})
			l.queue.giveBack(step)
			l.queue.endRound(step)
			repeat := l.queue.join(nil, place.number, nil)
			l.requireClaim("the repeat", repeat, shared, turnExclusive)
			l.queue.giveBack(repeat)
			later := l.write()
			later.step = true
			if l.queue.claim(later, []turnLock{{owner: alone}}, turnShared, true, 0) {
				l.Error("a later step locks an issue that the waiting step needs alone")
			}
			for _, w := range []*turn{later, repeat, step, place} {
				l.queue.end(w)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			l := &placeLine{T: t, queue: newTurnQueue(TurnLimits{Places: 8}), issue: turnLock{owner: turnIssues(1)[0]}}
			test.play(l)
			if len(l.queue.turns)+len(l.queue.byLock)+len(l.queue.loads) > 0 {
				t.Errorf("%d writers and %d loads are left in the queue, want none", len(l.queue.turns), len(l.queue.loads))
			}
		})
	}
}
