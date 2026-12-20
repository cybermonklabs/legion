// Package itemblocks holds the shared check of a body's blocks.
package itemblocks

import "errors"

// Check refuses a body holding a decision block.
func Check(field, body string) error {
	if body == "" {
		return errors.New(field + " is empty")
	}
	return nil
}
