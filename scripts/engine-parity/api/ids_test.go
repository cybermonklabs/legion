//go:build engineparity

package pmdoc

import "fmt"

// Each call of the dump mints block ids from a counter of its own (SetBlockIDGenerator).
func init() {
	parityResetIDs = func() {
		minted := 0
		SetBlockIDGenerator(func() string {
			minted++
			return fmt.Sprintf("parity-minted-%06d", minted)
		})
	}
}
