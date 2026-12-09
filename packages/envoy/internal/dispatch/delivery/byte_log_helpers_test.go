package delivery

import "github.com/sjawhar/envoy/internal/logtest"

// byteLog is a log a test reads as bytes. Bytes takes a snapshot without exposing the buffer's
// storage.
type byteLog struct {
	logtest.Buffer
}

// Bytes is a copy of everything logged so far.
func (l *byteLog) Bytes() []byte { return []byte(l.String()) }
