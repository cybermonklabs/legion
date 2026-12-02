package main

import (
	"io"
	"log"
	"os"
	"time"
)

// logTimeLayout is the time every line of the harness starts with: UTC, to the microsecond, as the
// log package's LstdFlags|Lmicroseconds|LUTC write it.
const logTimeLayout = "2006/01/02 15:04:05.000000"

// newLogger is the harness's one logger (F-dispatch-server-445): every line of every command starts
// with its UTC time to the microsecond, then "loadgen <name>: ", so the logs of one run merge and
// compare by time. It writes each line to every sink, and to stderr when sinks names none.
func newLogger(name string, sinks ...io.Writer) *log.Logger {
	return newLoggerAt(time.Now, name, sinks...)
}

// newLoggerAt is newLogger with the clock its lines are stamped from.
func newLoggerAt(now func() time.Time, name string, sinks ...io.Writer) *log.Logger {
	var out io.Writer
	switch len(sinks) {
	case 0:
		out = os.Stderr
	case 1:
		out = sinks[0]
	default:
		out = io.MultiWriter(sinks...)
	}
	return log.New(stampedWriter{now: now, out: out}, "loadgen "+name+": ", 0)
}

// stampedWriter writes each line the logger hands it after the time now gives, in UTC.
type stampedWriter struct {
	now func() time.Time
	out io.Writer
}

func (w stampedWriter) Write(line []byte) (int, error) {
	stamped := make([]byte, 0, len(logTimeLayout)+1+len(line))
	stamped = w.now().UTC().AppendFormat(stamped, logTimeLayout)
	stamped = append(stamped, ' ')
	stamped = append(stamped, line...)
	if _, err := w.out.Write(stamped); err != nil {
		return 0, err
	}
	return len(line), nil
}
