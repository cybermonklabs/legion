//go:build testhooks

package docs

import (
	"testing"
)

func proseFixture100KiB(t *testing.T) string { return proseMarkdown(t, 100<<10) }
