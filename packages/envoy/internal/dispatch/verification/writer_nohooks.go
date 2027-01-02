//go:build !testhooks

package verification

func (w *Writer) logReadFault() error { return nil }
