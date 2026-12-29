package textout

import (
	"fmt"
	"io"
)

type Printer struct {
	W   io.Writer
	Err error
}

func (p *Printer) Printf(format string, args ...any) {
	if p.Err != nil {
		return
	}
	_, p.Err = fmt.Fprintf(p.W, format, args...)
}
