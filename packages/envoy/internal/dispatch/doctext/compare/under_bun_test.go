//go:build !editorengine

package compare_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
)

func editorUnder(_ *testing.T, peer *doctexttest.Peer) editorcode.Caller { return peer }
