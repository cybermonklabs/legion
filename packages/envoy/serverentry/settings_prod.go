//go:build !testhooks

package serverentry

func checkRead(bool, string) {}

func markParsingEnded() {}

func resetMarker() {}
