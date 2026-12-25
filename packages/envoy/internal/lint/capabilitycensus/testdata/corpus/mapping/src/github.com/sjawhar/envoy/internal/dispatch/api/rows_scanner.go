package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// lockedTitle scans a title, and refuses a null one with a mapped refusal: Scan hands a
// destination's own Scan error back wrapped.
type lockedTitle struct{ text string }

func (t *lockedTitle) Scan(src any) error {
	text, ok := src.(string)
	if !ok {
		return errorf(apicode.IssueClaimed, "the title is locked")
	}
	t.text = text
	return nil
}

// readLockedTitle reads a row's title into a module type with a Scan method of its own.
// corpus+: mapping/scan-into-module-scanner
func readLockedTitle(ctx context.Context, key string) (string, error) {
	var title lockedTitle
	err := rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
	return title.text, err
}

// The caller tests the read's not-found and drops it, as mapping/admitted-errnorows-tested-and-dropped
// does, but the rest of the read's error can carry the destination's refusal.
// corpus: mapping/scan-into-module-scanner
func (s *server) handleLockedTitle(w http.ResponseWriter, r *http.Request) {
	title, err := readLockedTitle(r.Context(), r.Header.Get("Key"))
	if errors.Is(err, pgx.ErrNoRows) {
		title = ""
	} else if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, title)
}

func (s *server) judgeLockedTitle(input string) (*ruleAtCall, error) { return nil, nil }
