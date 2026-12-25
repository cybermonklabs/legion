package api

import (
	"context"
	"net/http"
)

// retry runs try once more on failure and answers its error.
// corpus+: sink/admitted-retry-of-a-closed-field-func
func retry(try func() error) error {
	if err := try(); err == nil {
		return nil
	}
	return try()
}

// keepAttempt keeps the attempt a later write retries in a field of the server.
// corpus+: sink/admitted-retry-of-a-closed-field-func
func (s *server) keepAttempt(text string) {
	s.attempt = func() error { return refuseRow(text) }
}

// The retry's call site passes a func value read from a field that only a function literal writes,
// and the judge reaches the literal's rule.
// corpus: sink/admitted-retry-of-a-closed-field-func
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

// fallbackKey is the request context's key of a fallback a caller hands in.
type fallbackKey struct{}

// retryFallback runs try once more on failure and answers its error.
// corpus+: sink/retry-of-a-field-func-with-an-open-write
func retryFallback(try func() error) error {
	if err := try(); err == nil {
		return nil
	}
	return try()
}

// keepFallback writes the field with a function literal, whose rule the judge reaches.
// corpus+: sink/retry-of-a-field-func-with-an-open-write
func (s *server) keepFallback(text string) {
	s.fallback = func() error { return refuseRow(text) }
}

// adoptFallback writes the same field with a value the request's context holds, which no function
// of the module names.
// corpus+: sink/retry-of-a-field-func-with-an-open-write
func (s *server) adoptFallback(r *http.Request) {
	s.fallback = r.Context().Value(fallbackKey{}).(func() error)
}

// The field the retry runs has one write the census follows and one it cannot, so the rule the
// call makes is not the judge's alone.
// corpus: sink/retry-of-a-field-func-with-an-open-write
func (s *server) handleRetryFallback(w http.ResponseWriter, r *http.Request) {
	s.keepFallback(r.Method)
	if r.Header.Get("Fallback") != "" {
		s.adoptFallback(r)
	}
	if err := retryFallback(s.fallback); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeRetryFallback(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// relayKey is the request context's key of a relay a caller hands in.
type relayKey struct{}

// retryRelay runs try once more on failure and answers its error.
// corpus+: sink/retry-of-a-parameter-field-func-with-an-open-argument
func retryRelay(try func() error) error {
	if err := try(); err == nil {
		return nil
	}
	return try()
}

// setRelay is the one method that writes the field, from its parameter.
// corpus+: sink/retry-of-a-parameter-field-func-with-an-open-argument
func (s *server) setRelay(relay func() error) {
	s.relay = relay
}

// keepRelay passes setRelay a function literal, whose rule the judge reaches.
// corpus+: sink/retry-of-a-parameter-field-func-with-an-open-argument
func (s *server) keepRelay(text string) {
	s.setRelay(func() error { return refuseRow(text) })
}

// adoptRelay passes setRelay a value the request's context holds, which no function of the module
// names.
// corpus+: sink/retry-of-a-parameter-field-func-with-an-open-argument
func (s *server) adoptRelay(r *http.Request) {
	s.setRelay(r.Context().Value(relayKey{}).(func() error))
}

// The field's one write is a parameter, and one of that method's call sites passes a value the
// census cannot follow, so the rule the retry makes is not the judge's alone.
// corpus: sink/retry-of-a-parameter-field-func-with-an-open-argument
func (s *server) handleRetryRelay(w http.ResponseWriter, r *http.Request) {
	s.keepRelay(r.Method)
	if r.Header.Get("Relay") != "" {
		s.adoptRelay(r)
	}
	if err := retryRelay(s.relay); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeRetryRelay(input string) (*ruleAtCall, error) {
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

// attemptKey is the request context's key of the attempt withAttempt stores.
type attemptKey struct{}

// withAttempt is r with a function literal under attemptKey, the one store of the key, whose rule
// the judge reaches.
// corpus+: sink/admitted-retry-of-a-context-func-its-key-stores
func withAttempt(r *http.Request, text string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), attemptKey{}, func() error { return refuseRow(text) }))
}

// The call runs the value the request's context holds under attemptKey, which only withAttempt
// stores, so the rule it makes is the judge's.
// corpus: sink/admitted-retry-of-a-context-func-its-key-stores
func (s *server) handleRetryContext(w http.ResponseWriter, r *http.Request) {
	r = withAttempt(r, r.Method)
	if try, ok := r.Context().Value(attemptKey{}).(func() error); ok {
		if err := try(); err != nil {
			s.writeHandlerError(w, r, err)
		}
	}
}

func (s *server) judgeRetryContext(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}
