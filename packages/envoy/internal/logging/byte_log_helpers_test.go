package logging

import "github.com/cybermonklabs/legion/packages/envoy/internal/logtest"

type byteLog struct {
	logtest.Buffer
}

func (l *byteLog) Bytes() []byte { return []byte(l.String()) }
