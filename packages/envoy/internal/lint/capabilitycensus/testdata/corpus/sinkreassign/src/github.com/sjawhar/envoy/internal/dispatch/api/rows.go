package api

import (
	"errors"
	"net/http"
)

// errStaleMark is a sentinel the writer maps by errors.Is, but module code assigns it after its
// declaration, so its value is whatever was assigned last.
var errStaleMark = errors.New("the mark is stale")

// resetStaleMark reassigns the mapped sentinel. No route reaches it.
// corpus: sink/sentinel-reassigned
func resetStaleMark(text string) {
	errStaleMark = errors.New(text)
}

func (s *server) handleReassign(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, "written")
}

func (s *server) judgeReassign(input string) (*ruleAtCall, error) { return nil, nil }
