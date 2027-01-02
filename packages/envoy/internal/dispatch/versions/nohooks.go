//go:build !testhooks

package versions

func beforeWrite(string) {}

func duringFold(string, int) {}
