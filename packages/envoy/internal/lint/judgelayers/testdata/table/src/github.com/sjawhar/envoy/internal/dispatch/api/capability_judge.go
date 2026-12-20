package api

import (
	"errors"
	"fmt"
)

var errFailed = errors.New("the check failed")

func deniedStep(err error) string { return err.Error() }

func allowedStep() string { return "allowed" }

// judgeStep runs the judge of each row of routeLayerTable that applies to the route, in the
// table's order, then the route's judge, and calls nothing else but what JudgeStepCalls names, in
// its own body and in the function literals it defines and calls.
func (s *server) judgeStep(route *apiRoute, step string, judge func(string) error) (verdict string, err error) {
	defer func() {
		if err == nil && verdict == "" {
			err = fmt.Errorf("the check of %s stated no verdict", step)
		}
	}()
	refused := func(err error) (string, error) {
		if errors.Is(err, errFailed) {
			return "", fmt.Errorf("the check of %s: %w", step, err)
		}
		return deniedStep(err), nil
	}
	for _, layer := range routeLayerTable {
		if !layer.applies(route) {
			continue
		}
		if err := layer.judge(s, step); err != nil {
			return refused(err)
		}
	}
	if err := judge(step); err != nil {
		return refused(err)
	}
	return allowedStep(), nil
}
