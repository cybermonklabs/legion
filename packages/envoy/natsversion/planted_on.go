//go:build hubruletest

package natsversion

import "fmt"

func PlantedLog(format string, args ...any) { _, _ = fmt.Printf(format, args...) }
