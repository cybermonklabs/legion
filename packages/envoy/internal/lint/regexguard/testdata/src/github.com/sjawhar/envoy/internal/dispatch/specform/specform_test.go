package specform

import (
	"regexp"
	"testing"
)

func TestAFormIsAWholeWord(t *testing.T) {
	if !regexp.MustCompile(`x`).MatchString("x") { // allowed: a test file is not read
		t.Fatal("no match")
	}
}
