//go:build !linux

package main

import (
	"context"
	"fmt"
	"io"
)

func followNativeVerdict(_ context.Context, _ io.Reader, _ io.Writer, _, _, _, _ string) error {
	return usageError{fmt.Errorf("--follow is supported only on Linux")}
}
