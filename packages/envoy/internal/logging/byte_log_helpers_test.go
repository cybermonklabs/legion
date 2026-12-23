package logging

import "github.com/sjawhar/envoy/internal/logtest"

type byteLog struct {
	logtest.Buffer
}

// Bytes is a copy of everything logged so far.
func (l *byteLog) Bytes() []byte { return []byte(l.String()) }
