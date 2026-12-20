//go:build race

package racedtest

import "time"

// settle holds a race build's helper.
func settle() {
	time.Sleep(time.Millisecond)
}
