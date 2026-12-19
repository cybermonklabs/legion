package api

import "errors"

var errRefused = errors.New("refused")

func routeScopeRefusal(step string) error { return nil }

func authorityRefusal(step string) error { return nil }

func readStepTargets(step string) error { return nil }

// judgeStep calls each wrapper's predicate in the order a request meets the wrappers, and then
// the route's judge.
func (s *server) judgeStep(step string, judge func(string) error) error {
	if err := routeScopeRefusal(step); err != nil {
		return err
	}
	if err := authorityRefusal(step); err != nil {
		return err
	}
	if err := readStepTargets(step); err != nil {
		return errRefused
	}
	return judge(step)
}
