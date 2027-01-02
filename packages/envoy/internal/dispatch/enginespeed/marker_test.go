package main

import "testing"

func TestAWrittenListKeepsTheSignOfItsStoredList(t *testing.T) {
	for _, one := range []struct{ name, stored, written, want string }{
		{"a list after a list", "* a\n* b\n  - c", "- a\n- d\n  - c\n-", "* a\n* d\n  - c\n*"},
		{"a list by itself", "- a\n- b", "- a\n- c", "- a\n- c"},
		{"a numbered list after another", "3) a\n4) b", "3. a\n4. c\n\n   1. d", "3) a\n4) c\n\n   1. d"},
		{"a paragraph that begins with a sign", "\\* a", "- b", "- b"},
	} {
		if got := withMarkerOf(one.stored, one.written); got != one.want {
			t.Errorf("%s: %q becomes %q, want %q", one.name, one.written, got, one.want)
		}
	}
}
