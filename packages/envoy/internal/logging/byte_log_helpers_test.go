package logging

import "github.com/sjawhar/envoy/logtest"

type byteLog struct {
	logtest.Buffer
}

func (l *byteLog) Bytes() []byte { return []byte(l.String()) }
