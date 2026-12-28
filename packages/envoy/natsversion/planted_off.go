//go:build !hubruletest

package natsversion

func PlantedLog(format string, args ...any) { _, _ = format, args }
