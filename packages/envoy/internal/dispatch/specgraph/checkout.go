package specgraph

import (
	"errors"
	"strings"
)

// Top is the top of the work tree of the clone at Dir, as git rev-parse --show-toplevel names it,
// or an error that holds git's reason (gitReason), as for a directory where git finds no work
// tree, such as the clone's .git.
func (g GitHistory) Top() (string, error) {
	if err := g.dirFault(); err != nil {
		return "", err
	}
	out, err := g.git("", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", errors.New(gitReason(err))
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}
