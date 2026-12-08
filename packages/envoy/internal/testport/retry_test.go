package testport

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"
)

func TestRetryAddressInUse(t *testing.T) {
	t.Parallel()
	t.Run("a taken port is retried", func(t *testing.T) {
		t.Parallel()
		calls := 0
		err := RetryAddressInUse(func() error {
			calls++
			if calls == 1 {
				return fmt.Errorf("bind the first port: %w", syscall.EADDRINUSE)
			}
			return nil
		})
		if err != nil || calls != 2 {
			t.Fatalf("start returned %v after %d attempts, want success after two", err, calls)
		}
	})
	t.Run("another failure stops at once", func(t *testing.T) {
		t.Parallel()
		calls := 0
		err := RetryAddressInUse(func() error {
			calls++
			return syscall.EACCES
		})
		if !errors.Is(err, syscall.EACCES) || calls != 1 {
			t.Fatalf("start returned %v after %d attempts, want EACCES after one", err, calls)
		}
	})
	t.Run("the bound names every failure", func(t *testing.T) {
		t.Parallel()
		calls := 0
		err := RetryAddressInUse(func() error {
			calls++
			return fmt.Errorf("bind %d: %w", calls, syscall.EADDRINUSE)
		})
		if !errors.Is(err, syscall.EADDRINUSE) || calls != 3 {
			t.Fatalf("start returned %v after %d attempts, want EADDRINUSE after three", err, calls)
		}
		for attempt := 1; attempt <= 3; attempt++ {
			want := fmt.Sprintf("attempt %d: bind %d:", attempt, attempt)
			if !strings.Contains(err.Error(), want) {
				t.Errorf("failure %q does not name %q", err, want)
			}
		}
	})
}
