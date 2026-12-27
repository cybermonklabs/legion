package roleservice

import (
	"context"

	"github.com/sjawhar/envoy/internal/mailbox"
	"github.com/sjawhar/envoy/rolelease"
)

type ender struct {
	*Engine
	role rolelease.Role
}

// ender does what has to happen before a copy of role ends without a receipt.
func (e *Engine) ender(role rolelease.Role) mailbox.Ender { return ender{e, role} }

func (e ender) Tell(ctx context.Context, c mailbox.Copy, end mailbox.End) error { return nil }

func (e ender) NoteGap(ctx context.Context, c mailbox.Copy) error { return nil }
