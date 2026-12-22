package api

import (
	"net/http"

	"example.com/applier"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// observeApplied is the observer of the applier's runs the module registers, whose rule the judge
// reaches.
// corpus+: unread/admitted-outside-callback-parameter-the-table-names
func observeApplied() error {
	return errorf(apicode.IssueClaimed, "another session claimed this issue")
}

// corpus: unread/admitted-outside-callback-parameter-the-table-names
// Its callback calls the run applier.Apply hands it, which runs the function it is handed and then
// the observer the module registered, as Census.Callbacks names it.
func (s *server) handleApplied(w http.ResponseWriter, r *http.Request) {
	applier.Observe(observeApplied)
	_ = applier.Apply(func(run func(func() error) error) error {
		return run(func() error { return nil })
	})
}

// corpus: unread/callback-literals-swapped
// Its two observer literals swapped places after Census.Callbacks pinned each one's code, so each
// place's pin holds the other literal's.
func (s *server) handleAppliedSwapped(w http.ResponseWriter, r *http.Request) {
	applier.Observe(func() error { return nil })
	applier.Observe(func() error { _ = r.Method; return nil })
	_ = applier.ApplyEach(func(run func(func() error) error) error {
		return run(func() error { return nil })
	})
}

func (s *server) judgeApplied(input string) (*ruleAtCall, error) {
	if err := observeApplied(); err != nil {
		return nil, err
	}
	return nil, nil
}
