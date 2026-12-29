package duty_test

import "github.com/cybermonklabs/legion/packages/envoy/internal/logtest"

type markedLog struct {
	logtest.Buffer
	from int
}

func (l *markedLog) Reset() { l.from = l.Buffer.Len() }

func (l *markedLog) String() string { return l.Buffer.String()[l.from:] }
