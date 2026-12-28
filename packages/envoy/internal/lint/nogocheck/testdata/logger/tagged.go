//go:build nogo_test_tagged

package logger

import "fmt"

func logf(format string, args ...any) { fmt.Printf(format, args...) }
