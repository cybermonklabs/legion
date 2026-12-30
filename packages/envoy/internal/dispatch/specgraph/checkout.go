package specgraph

import (
	"errors"
	"strings"
)

func (g GitHistory) Top() (string, error) {
	if err := g.dirFault(); err != nil {
		return "", err
	}
	out, err := g.command("rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", errors.New(gitReason(err))
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}
