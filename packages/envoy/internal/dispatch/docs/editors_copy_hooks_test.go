//go:build testhooks && !editorengine

package docs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
)

const (
	spelledByGo     = "[d] words"
	spelledByEditor = `\[d] words`
)

func editorsCopy(*testing.T) doctext.Codec { return doctexttest.Respelled() }
