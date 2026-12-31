package goingagent

import (
	"fmt"
	"os"
	"testing"

	"go.uber.org/goleak"
)

type askedOnce struct{ m *testing.M }

func (a askedOnce) Run() int {
	code := a.m.Run()
	if repeats := decisionsAsked.twice(); len(repeats) != 0 {
		fmt.Fprintf(os.Stderr, "FAIL: %d questions were asked again in the same run against the same state, which the run must decide once:\n", len(repeats))
		for _, repeat := range repeats {
			fmt.Fprintln(os.Stderr, "  "+repeat)
		}
		return max(code, 1)
	}
	return code
}

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(askedOnce{m})
}
