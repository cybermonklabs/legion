package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

// answerLimit is a walk stop that refuses with the code its caller gives it, so the code is the
// caller's refusal: limitName gives it a 403.
func answerLimit(size int, code apicode.Code) error {
	if size > 64 {
		return errorf(code, "the name runs past its limit")
	}
	return nil
}

func (s *server) limitName(name string) error {
	return answerLimit(len(name), apicode.ProjectScope)
}
