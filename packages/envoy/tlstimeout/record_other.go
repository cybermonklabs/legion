//go:build !unix

package tlstimeout

import "context"

func (r *Recorder) RecordContext(context.Context, string, Event) {}
