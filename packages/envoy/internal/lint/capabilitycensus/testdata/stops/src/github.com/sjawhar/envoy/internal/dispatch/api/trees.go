package api

import (
	"context"
	"errors"
	"fmt"
	"log"
)

// storeTrees is a walk stop whose callers drop its error: logTrees logs it, writeTrees returns it,
// and wrapTrees hands it to a helper that wraps it.
func (s *server) storeTrees(name string) error {
	if name == "" {
		return errors.New("the table refused the trees")
	}
	return nil
}

func (s *server) logTrees(name string) {
	if err := s.storeTrees(name); err != nil {
		log.Printf("store the trees of %s: %v", name, err)
	}
}

func (s *server) writeTrees(name string) error {
	err := s.storeTrees(name)
	return err
}

func (s *server) wrapTrees(name string) error {
	err := s.storeTrees(name)
	return wrapTreeStore(err)
}

func wrapTreeStore(err error) error {
	return fmt.Errorf("store the trees: %w", err)
}

// readBlocks is a walk stop that drops the errors of what it calls: it answers its context's
// error, and at its last return the parse's too.
func readBlocks(ctx context.Context, text string) (int, error) {
	count, err := parseBlocks(text)
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err != nil {
		return 0, err
	}
	return count, nil
}

func parseBlocks(text string) (int, error) {
	if text == "" {
		return 0, errors.New("no blocks")
	}
	return len(text), nil
}
