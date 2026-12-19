package api

import "net/http"

type server struct {
	checker checker
	drafts  draftChecker
}

type commentInput struct {
	Body string `json:"body"`
}

// writingCheck reads a write's prose for the person who reads it.
func (s *server) writingCheck(r *http.Request, input any) {}

// postComment calls the check itself.
func (s *server) postComment(w http.ResponseWriter, r *http.Request) {
	s.writingCheck(r, nil)
}

// putCommentBody reaches the check through a helper of api.
func (s *server) putCommentBody(w http.ResponseWriter, r *http.Request) {
	s.saveBody(r)
}

func (s *server) saveBody(r *http.Request) { s.writingCheck(r, nil) }

// postMessage reaches the check in a function literal it hands a call.
func (s *server) postMessage(w http.ResponseWriter, r *http.Request) {
	s.inTransaction(func() { s.writingCheck(r, nil) })
}

func (s *server) inTransaction(write func()) { write() }

// checker is what an ask's handler checks its prose through.
type checker interface{ check(r *http.Request) }

type proseChecker struct{ s *server }

func (c proseChecker) check(r *http.Request) { c.s.writingCheck(r, nil) }

// postAsk reaches the check in the method an interface's call reaches.
func (s *server) postAsk(w http.ResponseWriter, r *http.Request) { s.checker.check(r) }

// dryRunResult takes prose its dry run does not read, and reaches no check.
func (s *server) dryRunResult(w http.ResponseWriter, r *http.Request) {}

// postHandoff carries no prose, and reaches no check.
func (s *server) postHandoff(w http.ResponseWriter, r *http.Request) {}

// getComments names a reader rule, but a GET is no write.
func (s *server) getComments(w http.ResponseWriter, r *http.Request) {}

// deleteNote names a reader rule, but a DELETE takes no body the check reads.
func (s *server) deleteNote(w http.ResponseWriter, r *http.Request) {}

// editComment is the plant: a write whose prose policy names a reader rule, and that checks
// nothing.
func (s *server) editComment(w http.ResponseWriter, r *http.Request) {}

// dryRunDraft gives a dry-run reason, and reaches the check.
func (s *server) dryRunDraft(w http.ResponseWriter, r *http.Request) { s.writingCheck(r, nil) }

// draftChecker has a method of the check's name that is not the server's check.
type draftChecker struct{}

func (draftChecker) writingCheck(r *http.Request, input any) {}

// postNote calls a function named writingCheck that is not the check.
func (s *server) postNote(w http.ResponseWriter, r *http.Request) { s.drafts.writingCheck(r, nil) }
