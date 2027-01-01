package look

import (
	"context"
	"time"
)

const aboveFor = time.Minute

// Tail waits for a copy that lies Above the mailboxes' last number: it returns Copy's verdict once
// the last number reaches it, as after a leader that was behind, and a Sign once the number has
// stayed above for a minute and the leader then shows it so twice.
func (m *Mailboxes) Tail(ctx context.Context, own Copy) (Verdict, error) {
	above := func(v Verdict) bool { return v == Above }
	for began := m.cfg.Clock.Now(); ; {
		look, err := m.look(own)(ctx)
		if err != nil {
			return Uncounted, err
		}
		if !above(look.Verdict) {
			return m.Copy(ctx, own)
		}
		if m.cfg.Clock.Now().Sub(began) >= aboveFor {
			break
		}
		if err := m.cfg.Clock.Sleep(ctx, m.cfg.Retry); err != nil {
			return Uncounted, err
		}
	}
	look, err := m.confirm(ctx, m.look(own), above)
	switch {
	case err != nil:
		return Uncounted, err
	case above(look.Verdict):
		return Sign, nil
	}
	return m.Copy(ctx, own)
}
