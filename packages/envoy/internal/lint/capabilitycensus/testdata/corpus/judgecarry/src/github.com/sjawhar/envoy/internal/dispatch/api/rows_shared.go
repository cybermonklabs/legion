package api

import (
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func (s *server) handleShared(w http.ResponseWriter, r *http.Request) {
	notifyWatchers(r.Method)
	notifyFollowers(r.Method)
	_ = watchersLabel(r.Method)
	_ = heldWatchersLabel(r.Method)
	_ = describedWatchersLabel(r.Method)
	_ = valuedWatchersLabel(r.Method)
	for _, err := range []error{
		sharedConditional(r.Method),
		followerRefusal(r.Method),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeShared(input string) (*ruleAtCall, error) {
	notifyWatchers(input)
	notifyFollowers(input)
	_ = watchersLabel(input)
	_ = heldWatchersLabel(input)
	_ = describedWatchersLabel(input)
	_ = valuedWatchersLabel(input)
	if err := sharedConditional(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// The write's and the judge's shared drop, moved into a function that answers no error and logs.
// corpus: judgecarry/admitted-shared-drop
func notifyWatchers(state string) {
	if err := watchRefusal(state); err != nil {
		slog.Warn("the watchers were not told of the write", "err", err)
	}
}

func watchRefusal(state string) error {
	if state == "muted" {
		return errorf(apicode.ProjectScope, "the watchers' project is muted")
	}
	return nil
}

// corpus: judgecarry/admitted-shared-drop-logged-value-answering-zero
func watchersLabel(state string) string {
	label, err := labelWatchers(state)
	if err != nil {
		slog.Warn("the watchers' label was not read", "err", docs.LoggedError(err))
		return ""
	}
	return label
}

// corpus: judgecarry/shared-drop-logged-value-answering-a-label
func heldWatchersLabel(state string) string {
	label, err := labelWatchers(state)
	if err != nil {
		slog.Warn("the watchers' label was not read", "err", docs.LoggedError(err))
		return "muted"
	}
	return label
}

// corpus: judgecarry/shared-drop-logged-through-a-string
func describedWatchersLabel(state string) string {
	label, err := labelWatchers(state)
	if err != nil {
		slog.Warn("the watchers' label was not read", "err", describedError(err))
	}
	return label
}

// corpus: judgecarry/shared-drop-logged-through-an-unnamed-value
func valuedWatchersLabel(state string) string {
	label, err := labelWatchers(state)
	if err != nil {
		slog.Warn("the watchers' label was not read", "err", loggedValue(err))
		return ""
	}
	return label
}

func labelWatchers(state string) (string, error) {
	if state == "silent" {
		return "", errorf(apicode.ProjectScope, "the watchers' project is silent")
	}
	return state, nil
}

func loggedValue(err error) slog.Value {
	return slog.AnyValue(err)
}

func describedError(err error) string {
	return err.Error()
}

// sharedConditional is the write's and the judge's step, which returns the rule's error only
// where the write is strict.
// corpus+: judgecarry/shared-drop-conditional
func sharedConditional(state string) error {
	if err := conditionalWatchRefusal(state); err != nil {
		if state == "strict" {
			return err
		}
	}
	return nil
}

// corpus: judgecarry/shared-drop-conditional
func conditionalWatchRefusal(state string) error {
	if state == "strict" || state == "lenient" {
		return errorf(apicode.PreconditionFailed, "the watch's precondition no longer holds")
	}
	return nil
}

// notifyFollowers is the shared drop of followerRefusal, which the handler also calls itself.
func notifyFollowers(state string) {
	if err := followerRefusal(state); err != nil {
		slog.Warn("the followers were not told of the write", "err", err)
	}
}

// The handler calls this rule itself, beside the shared drop.
// corpus: judgecarry/shared-drop-write-applies-elsewhere
func followerRefusal(state string) error {
	if state == "unfollowed" {
		return errorf(apicode.IssueClaimed, "another session claimed the follow")
	}
	return nil
}

// watchNotice is a write's notice to its watchers, which keeps the rule's error it met.
type watchNotice struct {
	failed error
}

// The shared drop stores the rule's error in a field of its receiver, which a write answers.
// corpus+: sink/notice-field-answered
func (n *watchNotice) notify(state string) {
	if err := leakedWatchRefusal(state); err != nil {
		slog.Warn("the watchers were not told of the write", "err", err)
		n.failed = err
	}
}

func leakedWatchRefusal(state string) error {
	if state == "muted" {
		return errorf(apicode.ProjectScope, "the watchers' project is muted")
	}
	return nil
}

// corpus: sink/notice-field-answered
func (s *server) handleNotice(w http.ResponseWriter, r *http.Request) {
	notice := &watchNotice{}
	notice.notify(r.Method)
	if notice.failed != nil {
		s.writeHandlerError(w, r, notice.failed)
	}
}

func (s *server) judgeNotice(input string) (*ruleAtCall, error) {
	notice := &watchNotice{}
	notice.notify(input)
	return nil, nil
}
