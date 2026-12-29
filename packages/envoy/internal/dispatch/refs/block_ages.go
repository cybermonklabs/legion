package refs

import (
	"context"
	"crypto/sha256"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type TextAges struct {
	Before, Version int
	since           map[[sha256.Size]byte]textAge
}

type textAge struct {
	version int32
	at      time.Time
}

func ReadTextAges(_ context.Context, _ store.Queryer, _ versions.Form, _ string, before, version int, earlier TextAges) (TextAges, error) {
	return TextAges{Before: before, Version: version, since: earlier.since}, nil
}

func (a TextAges) textSince(version int, versionAt time.Time, bodies []*string) ([]int32, []time.Time) {
	since, at := make([]int32, len(bodies)), make([]time.Time, len(bodies))
	for index := range bodies {
		since[index], at[index] = int32(version), versionAt
	}
	return since, at
}
