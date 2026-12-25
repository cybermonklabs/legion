package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Holds stops: each pins the refusals beneath it, and each row plants one change beside its pins.

// errAnchorMissing is the error of a mark that is gone, which writeHandlerError answers 409
// ANCHOR_MISSING.
var errAnchorMissing = errors.New("the mark is gone")

// corpus: holds/admitted
func checkWords(text string) error {
	if text == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// corpus: holds/admitted-found
func suggestionKindFound(mark string) (kind string, found bool, err error) {
	switch mark {
	case "":
		return "", false, nil
	case "broken":
		return "", false, errorf(apicode.DocSchema, "the mark holds no kind")
	}
	return mark, true, nil
}

// corpus: holds/nc13-new-refusal
func decodeBody(body string) (string, error) {
	if body == "" {
		return "", errorf(apicode.InvalidBody, "the body is empty")
	}
	if len(body) > 64 {
		return "", errorf(apicode.RequestTooLarge, "the body runs past the route's limit")
	}
	if body == "foreign" {
		return "", errorf(apicode.ProjectScope, "the body names another project")
	}
	return body, nil
}

// corpus: holds/nc14-beneath
func (s *server) optionalActor(r *http.Request) (string, error) {
	session := r.Header.Get("Dispatch-Session")
	if err := resolveSession(session); err != nil {
		return "", err
	}
	return session, nil
}

func resolveSession(session string) error {
	if session == "foreign" {
		return errorf(apicode.ProjectScope, "the session belongs to another project")
	}
	return nil
}

// corpus: holds/refusal-moved
func answerLimit(size int) error {
	return limitNew(size)
}

// limitOld made the limit's refusal before it moved to limitNew; nothing calls it now.
func limitOld(size int) error {
	if size > 64 {
		return errorf(apicode.IssueClosed, "the name runs past its limit")
	}
	return nil
}

func limitNew(size int) error {
	if size > 64 {
		return errorf(apicode.IssueClosed, "the name runs past its limit")
	}
	return nil
}

var codesByName = map[string]apicode.Code{"closed": apicode.IssueClosed}

func codeFor(name string) apicode.Code { return codesByName[name] }

// corpus: holds/unread-code
func refuseCoded(name string) error {
	if name != "" {
		return errorf(codeFor(name), "the name is refused")
	}
	return nil
}

// corpus: holds/status-written
func answerConflict(w http.ResponseWriter, conflict bool) {
	if conflict {
		w.WriteHeader(http.StatusConflict)
	}
}

// corpus: holds/caller-filter-removed
func suggestionKindRemoved(mark string) (string, error) {
	if mark == "" {
		return "", errAnchorMissing
	}
	return mark, nil
}

func (s *server) applyRemoved(mark string) error {
	_, err := suggestionKindRemoved(mark)
	return err
}

// corpus: holds/caller-filter-indirect
func suggestionKindIndirect(mark string) (string, error) {
	if mark == "" {
		return "", errAnchorMissing
	}
	return mark, nil
}

func kindIndirect(mark string) (string, error) {
	return suggestionKindIndirect(mark)
}

func (s *server) applyIndirect(mark string) error {
	if _, err := kindIndirect(mark); err != nil && !errors.Is(err, errAnchorMissing) {
		return err
	}
	return nil
}

// corpus: holds/caller-filter-equality
func suggestionKindEqual(mark string) (string, error) {
	if mark == "" {
		return "", errAnchorMissing
	}
	return mark, nil
}

func (s *server) applyEqual(mark string) error {
	if _, err := suggestionKindEqual(mark); err != nil && err != errAnchorMissing {
		return err
	}
	return nil
}

var refusers = map[string]func(string) error{"closed": refuseClosedName}

func refuseClosedName(name string) error {
	if name == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// corpus: holds/beneath-unfollowed
func refuseThroughMap(name string) error {
	if refuse, ok := refusers[name]; ok {
		return refuse(name)
	}
	return nil
}

// corpus: holds/route-new-refusal
func stampRouted(name string) error {
	if name == "locked" {
		return errorf(apicode.PreconditionFailed, "another request holds the row")
	}
	if name == "foreign" {
		return errorf(apicode.ProjectScope, "the row belongs to another project")
	}
	return nil
}

func (s *server) handleHolds(w http.ResponseWriter, r *http.Request) {
	text := r.Method
	if _, found, err := suggestionKindFound(text); err != nil {
		s.writeHandlerError(w, r, err)
		return
	} else if !found {
		text = "plain"
	}
	answerConflict(w, text == "conflict")
	_, decodeErr := decodeBody(text)
	_, actorErr := s.optionalActor(r)
	for _, err := range []error{
		checkWords(text),
		decodeErr,
		actorErr,
		answerLimit(len(text)),
		refuseCoded(text),
		s.applyRemoved(text),
		s.applyIndirect(text),
		s.applyEqual(text),
		refuseThroughMap(text),
		stampRouted(text),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeHolds(input string) (*ruleAtCall, error) { return nil, nil }
