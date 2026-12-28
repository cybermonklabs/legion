package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"

type server struct{}

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

type other struct{}

func (other) Answered(t tx, id string) {}

func (s *server) closeAskTx(t tx, id string) {}

// answerTransition answers an ask, a listed site.
func (s *server) answerTransition(t tx, id string) {
	asks.Answered(t, id) // allowed: a listed site
}

// closeAsk closes an ask, a listed site.
func (s *server) closeAsk(t tx, id string) {
	s.closeAskTx(t, id) // allowed: a listed site, named by the method's own name
}

// plantedAnswer declines an ask, with no entry.
func plantedAnswer(t tx, id string) {
	asks.Resolved(t, id) // want `^threadwrites: api/ask_transitions\.go#plantedAnswer asks\.Resolved writes into a thread, and threadwrites\.Sites does not list it: list it there, and give it a row of ownDismissInventory \(internal/dispatch/api/own_dismiss_test\.go\) that names the route reaching it and whether it dismisses the writer's thread$`
}

// reviewAnswer closes an ask in a function literal, with no entry.
func reviewAnswer(s *server, t tx, id string) func() {
	return func() {
		s.closeAskTx(t, id) // want `^threadwrites: api/ask_transitions\.go#reviewAnswer closeAskTx writes into a thread, and`
	}
}

// closeAskTx is a function of the package by the method's name.
func closeAskTx(t tx, id string) {}

// closeBare calls the function closeAskTx bare, with no entry.
func closeBare(t tx, id string) {
	closeAskTx(t, id) // allowed: a bare call is no call of the method closeAskTx
}

// restoreAsk restores an ask's answer, with no entry.
func restoreAsk(t tx, id string) {
	asks.Restored(t, id) // want `^threadwrites: api/ask_transitions\.go#restoreAsk asks\.Restored writes into a thread, and`
}

// catchUpAsk records an answer an event caught up, with no entry.
func catchUpAsk(t tx, id string) {
	asks.Recorded(t, id) // want `^threadwrites: api/ask_transitions\.go#catchUpAsk asks\.Recorded writes into a thread, and`
}

// reopenAsk clears an ask's answer, with no entry.
func reopenAsk(t tx, id string) {
	asks.Reopened(t, id) // want `^threadwrites: api/ask_transitions\.go#reopenAsk asks\.Reopened writes into a thread, and`
}

// backfillAsk writes an ask's answer facts, with no entry.
func backfillAsk(t tx, id string) {
	asks.AnswerFacts(t, id) // want `^threadwrites: api/ask_transitions\.go#backfillAsk asks\.AnswerFacts writes into a thread, and`
}

// otherAnswered calls an Answered that another name than asks qualifies.
func otherAnswered(o other, t tx, id string) {
	o.Answered(t, id) // allowed: Answered qualified by another name than asks
}
