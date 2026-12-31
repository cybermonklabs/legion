//go:build !testhooks

package events

type relayTestHooks struct{}

func (*relayTestHooks) beforePage() (ended func()) { return func() {} }

func (*relayTestHooks) beforeRead() (ended func()) { return func() {} }

func (*relayTestHooks) runAfterRead(int64, Gap) {}
