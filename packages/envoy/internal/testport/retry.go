package testport

import (
	"errors"
	"fmt"
)

// RetryAddressInUse calls start at most three times and returns nil on the first success.
// It retries only an address-already-in-use error. The final error names each failed attempt.
// start must stop its failed processes before it returns.
func RetryAddressInUse(start func() error) error {
	var failures []error
	for attempt := 1; attempt <= 3; attempt++ {
		err := start()
		if err == nil {
			return nil
		}
		failures = append(failures, fmt.Errorf("attempt %d: %w", attempt, err))
		if !AddressInUse(err) {
			break
		}
	}
	return errors.Join(failures...)
}
