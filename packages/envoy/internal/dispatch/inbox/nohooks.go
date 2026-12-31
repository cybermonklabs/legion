//go:build !testhooks

package inbox

import "context"

type importHooks struct{}

func importHooksOf(context.Context) *importHooks { return nil }

func (*importHooks) runAfterImporterHeld() {}

func (*importHooks) runBeforeAskStatement() {}
