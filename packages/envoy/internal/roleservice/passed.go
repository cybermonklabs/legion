package roleservice

import "context"

type passedKey struct{}

type passedCall struct {
	number  uint64
	changed bool
}

// PassedOn is the context of a call that a listener passed on, since it goes to no listener again. The function says
// after the call whether a listener serves the group by now, and by which number of the group's record. The listener
// that passed the call on then has to read that record again, and takes the call for one that did nothing here. So the
// function does not say it of a send whose message can be stored. The list of holders is no such call: a listener asks for
// it in its own name, and a page says itself who serves each group.
func PassedOn(ctx context.Context) (context.Context, func() (number uint64, changed bool)) {
	call := &passedCall{}
	return context.WithValue(ctx, passedKey{}, call), func() (uint64, bool) { return call.number, call.changed }
}

func passedOn(ctx context.Context) *passedCall {
	call, _ := ctx.Value(passedKey{}).(*passedCall)
	return call
}

func (c *passedCall) sideChanged(number uint64) { c.number, c.changed = number, true }

func (c *passedCall) maybeDone() {
	if c != nil {
		c.changed = false
	}
}
