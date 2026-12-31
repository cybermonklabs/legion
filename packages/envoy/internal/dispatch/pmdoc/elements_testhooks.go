//go:build testhooks

package pmdoc

func (s DocumentSize) TooLong() bool { return s.Bytes > MaxDocumentBytes }
