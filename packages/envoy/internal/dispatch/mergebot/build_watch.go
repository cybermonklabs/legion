package mergebot

import (
	"context"

	"github.com/google/uuid"
)

type buildFollowerKey struct {
	repo         string
	staging      uuid.UUID
	push         int
	run, cluster string
}

func (t *BuildTester) follow(ctx context.Context, s Staging, push int, run, token, cluster string) {}
