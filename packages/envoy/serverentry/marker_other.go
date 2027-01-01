//go:build testhooks && !linux

package serverentry

func markParsingEnded() { markerCalls.Add(1) }
