package api

// testWriter flushes with no FlushError in a test file.
type testWriter struct{}

func (testWriter) Flush() {} // allowed: a test file
