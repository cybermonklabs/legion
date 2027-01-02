//go:build !testhooks

package versions

func beforeWrite(string) {}

func beforeFold(string, int) {}
