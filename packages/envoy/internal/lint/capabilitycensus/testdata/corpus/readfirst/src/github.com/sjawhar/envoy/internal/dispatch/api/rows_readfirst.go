package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// missingNote is the refusal of a note no row holds, which the tree's HidesRow routes name.
func missingNote(string) error { return errorf(apicode.NotFound, "no such note") }

// requireCallerReads answers whether the caller may read the path's row, refusing it otherwise,
// and refuses where its caller hands it a refusal.
func (s *server) requireCallerReads(w http.ResponseWriter, r *http.Request, missing error) bool {
	if missing != nil || r.Header.Get("Reads") == "" {
		writeError(w, r, apicode.NotFound, "no such note")
		return false
	}
	return true
}

// answerHeldKey is the keyed layer's answer from a held key, which runs the read check first.
func (s *server) answerHeldKey(w http.ResponseWriter, r *http.Request) bool {
	if !s.requireCallerReads(w, r, nil) {
		return false
	}
	return true
}

// loadNote reads the path's row.
func (s *server) loadNote(r *http.Request) error {
	rows, err := sharedPool.Query(r.Context(), "select id from notes where id = $1", r.PathValue("id"))
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		return errorf(apicode.NotFound, "no such note")
	}
	return nil
}

// The read check's own argument is a literal the handler calls, which reads the row before the
// check runs.
// corpus: readfirst/literal-called-in-the-check-arguments
func (s *server) editNoteArgument(w http.ResponseWriter, r *http.Request) {
	if !s.requireCallerReads(w, r, func() error { return s.loadNote(r) }()) {
		return
	}
	WriteJSON(w, http.StatusOK, nil)
}

// The same literal called in a statement before the check.
// corpus: readfirst/literal-called-before-the-check
func (s *server) editNoteStatement(w http.ResponseWriter, r *http.Request) {
	missing := func() error { return s.loadNote(r) }()
	if !s.requireCallerReads(w, r, missing) {
		return
	}
	WriteJSON(w, http.StatusOK, nil)
}

// noteLabel renders the path's note, which it reads.
type noteLabel struct {
	s *server
	r *http.Request
}

// String reads the path's row and renders it.
// corpus+: readfirst/rendering-through-fmt-before-the-check
// corpus+: readfirst/rendering-method-called-before-the-check
func (l noteLabel) String() string {
	if err := l.s.loadNote(l.r); err != nil {
		return "no note"
	}
	return "note " + l.r.PathValue("id")
}

// The handler prints, before its read check, a value whose String reads the row: fmt.Sprint runs
// that String, and the READ-FIRST rule reads a call of a function outside the module as running
// nothing of it.
// corpus: readfirst/rendering-through-fmt-before-the-check
func (s *server) editNoteRendered(w http.ResponseWriter, r *http.Request) {
	_ = fmt.Sprint(noteLabel{s: s, r: r})
	if !s.requireCallerReads(w, r, nil) {
		return
	}
	WriteJSON(w, http.StatusOK, nil)
}

// The handler calls the same String itself before its read check.
// corpus: readfirst/rendering-method-called-before-the-check
func (s *server) editNoteRenderedDirectly(w http.ResponseWriter, r *http.Request) {
	_ = noteLabel{s: s, r: r}.String()
	if !s.requireCallerReads(w, r, nil) {
		return
	}
	WriteJSON(w, http.StatusOK, nil)
}
