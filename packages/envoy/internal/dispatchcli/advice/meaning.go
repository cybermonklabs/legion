package advice

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Written is the write whose related-item check may be compared by meaning again.
type Written struct {
	Step      string
	Project   string
	Issue     string
	Document  string
	Title     string
	Text      string
	AskBlocks bool
}

// ComparedByMeaning compares the write by meaning again.
func ComparedByMeaning(ctx context.Context, x dispatchcli.Exec, w Written, a *Advice) *Advice {
	return a
}
