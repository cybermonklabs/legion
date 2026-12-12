//go:build !testhooks

package refs

// versionParseCounter is empty: production builds count no parse for a test.
type versionParseCounter struct{}

func (*versionParseCounter) add() {}
