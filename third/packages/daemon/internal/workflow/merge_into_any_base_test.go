package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/phase"
)

type mergeCase struct {
	base      string
	otherPull bool
	child     bool
}

type movedOn struct {
	phase                phase.Phase
	status               string
	retros               int
	reportDefect, toRoot bool
}
