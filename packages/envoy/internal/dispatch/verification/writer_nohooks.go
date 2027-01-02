//go:build !testhooks

package verification

// logReadFault is a test build's planted failure of the writer's read of the journal after a
// publish step: outside one, nothing fails that read.
func (w *Writer) logReadFault() error { return nil }
