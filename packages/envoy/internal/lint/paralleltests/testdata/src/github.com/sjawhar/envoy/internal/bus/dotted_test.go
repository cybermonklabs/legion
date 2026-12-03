package bus

import . "testing"

// allowed: a test whose parameter is *T through a dot import of testing
func TestKeepsDottedParallel(t *T) {
	t.Parallel()
}

func TestBreaksDotted(t *T) {} // want `^paralleltests: TestBreaksDotted neither calls`
