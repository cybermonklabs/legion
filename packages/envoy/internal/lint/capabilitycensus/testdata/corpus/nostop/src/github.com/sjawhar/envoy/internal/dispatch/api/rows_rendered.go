package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// noteLabel renders a project's note from the people of the project, which it reads.
type noteLabel struct{ project string }

// String reads the people of the label's project and renders the label.
// corpus+: nostop/not-found-after-a-read-through-a-rendering-method
func (l noteLabel) String() string {
	rows, err := participantsPool.Query(context.Background(), "select login from people where project = $1", l.project)
	if err != nil {
		return ""
	}
	rows.Close()
	return l.project
}

// label is String under a name the walk does not leave out.
// corpus+: nostop/not-found-after-a-read-through-a-named-method
func (l noteLabel) label() string {
	rows, err := participantsPool.Query(context.Background(), "select login from people where project = $1", l.project)
	if err != nil {
		return ""
	}
	rows.Close()
	return l.project
}

// A 404 the handler makes only after a read of rows through String, a rendering method, which
// the walk leaves out of the function's calls: no read comes before the refusal, so the census
// reads the 404 as no rule and leaves it out of the comparison with the route's judge.
// corpus: nostop/not-found-after-a-read-through-a-rendering-method
func refuseUnlabeled(state string) error {
	if (noteLabel{project: state}).String() == "" {
		return errorf(apicode.NotFound, "no such note")
	}
	return nil
}

// The same 404 after the same read through label.
// corpus: nostop/not-found-after-a-read-through-a-named-method
func refuseUntagged(state string) error {
	if (noteLabel{project: state}).label() == "" {
		return errorf(apicode.NotFound, "no such note")
	}
	return nil
}
