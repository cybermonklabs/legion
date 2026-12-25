package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

type refusingLabel struct{ project string }

// A String that makes a refusal, which no judge is held to: the walks of the rules leave every
// method that renders or unwraps a value out.
// corpus: nostop/rendering-method-makes-a-refusal
func (l refusingLabel) String() string {
	if err := refuseLabel(l.project); err != nil {
		return err.Error()
	}
	return l.project
}

// corpus+: nostop/rendering-method-makes-a-refusal
func refuseLabel(project string) error {
	if project == "" {
		return errorf(apicode.NotFound, "no such label")
	}
	return nil
}
