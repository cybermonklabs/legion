// Package logger has the same types under each build tag. Whether Logf formats as fmt.Printf does, which
// vet's printf analyzer hands to the packages that import it, depends on the tag nogo_test_tagged.
package logger

// Logf passes its arguments to logf.
func Logf(format string, args ...any) { logf(format, args...) }
