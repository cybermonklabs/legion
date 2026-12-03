package bus

import tst "testing"

// allowed: a test whose parameter is *testing.T under another import name
func TestKeepsAliasedParallel(t *tst.T) {
	t.Parallel()
}

func TestBreaksAliased(t *tst.T) {} // want `^paralleltests: TestBreaksAliased neither calls`
