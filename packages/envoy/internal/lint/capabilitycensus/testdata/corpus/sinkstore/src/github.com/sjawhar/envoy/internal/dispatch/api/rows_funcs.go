package api

import "net/http"

// retry runs try once more on failure and answers its error.
// corpus+: sink/retry-of-a-field-func
func retry(try func() error) error {
	if err := try(); err == nil {
		return nil
	}
	return try()
}

// keepAttempt keeps the attempt a later write retries in a field of the server.
// corpus+: sink/retry-of-a-field-func
func (s *server) keepAttempt(text string) {
	s.attempt = func() error { return refuseRow(text) }
}

// The retry's call site passes a func value read from a field.
// corpus: sink/retry-of-a-field-func
func (s *server) handleRetry(w http.ResponseWriter, r *http.Request) {
	s.keepAttempt(r.Method)
	if err := retry(s.attempt); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeRetry(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// firstOf answers the first error it is given.
// corpus+: sink/spread-of-an-appended-slice
func firstOf(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// The variadic call spreads a slice built by append.
// corpus: sink/spread-of-an-appended-slice
func (s *server) handleSpread(w http.ResponseWriter, r *http.Request) {
	var errs []error
	errs = append(errs, refuseRow(r.Method))
	if err := firstOf(errs...); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeSpread(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}
