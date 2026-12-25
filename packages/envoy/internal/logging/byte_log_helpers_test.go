package logging

import "github.com/sjawhar/envoy/internal/logtest"

type byteLog struct {
	logtest.Buffer
}

func (l *byteLog) Bytes() []byte { return []byte(l.String()) }
