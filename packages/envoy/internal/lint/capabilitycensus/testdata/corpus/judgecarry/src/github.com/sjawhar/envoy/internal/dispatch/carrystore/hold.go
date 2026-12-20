// Package carrystore stands in for a package of the module that a judge's walk runs.
package carrystore

import "errors"

// ErrHeld is Hold's answer for a key another write holds.
var ErrHeld = errors.New("the key is held")

// A deferred literal that clears the named result err, in a package other than api.
// corpus: judgecarry/defer-clears-result-other-package
func Hold(key string) (err error) {
	defer func() {
		if err != nil && key == "released" {
			err = nil
		}
	}()
	if key == "held" || key == "released" {
		return ErrHeld
	}
	return nil
}
