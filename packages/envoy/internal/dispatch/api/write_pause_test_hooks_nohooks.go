//go:build !testhooks

package api

import "context"

func (*server) pauseContentWrite(context.Context, string) {}

func (*server) pauseUploadWrite(context.Context, artifactTarget, string) {}
