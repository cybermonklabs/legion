//go:build !testhooks

package docs

import "context"

type taskProgressWorker struct{}

func (*testHooks) taskProgressWorker() *taskProgressWorker { return nil }

func (*taskProgressWorker) askedPause() <-chan struct{} { return nil }

func (*taskProgressWorker) roundEnded(TaskProgressCause, bool) {}

func (*taskProgressWorker) holdIfPaused(context.Context) {}
