// Package plantdeep refuses two packages beneath an entry of package api.
package plantdeep

import "errors"

var ErrDeep = errors.New("refused two packages deep")

func Check(name string) error {
	if name == "deep" {
		return ErrDeep
	}
	return nil
}
