package carrystore

import "github.com/sjawhar/envoy/internal/dispatch/carryunits"

// Span answers ErrHeld at its check where carryunits.Offset, a function of another package,
// answers its plain error; Census.Translations names that check.
// corpus: judgecarry/imported-plain-translation
func Span(body string) error {
	_, err := carryunits.Offset(body, 1)
	if err != nil {
		return ErrHeld
	}
	return nil
}

// Skip binds the plain error of carryunits.Offset, a function of another package, to _;
// Census.Translations names that call.
// corpus: judgecarry/imported-plain-drop
func Skip(body string) error {
	if body == "" {
		return ErrHeld
	}
	_, _ = carryunits.Offset(body, 1)
	return nil
}
