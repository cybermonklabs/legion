package kvpublish

import "testing"

func TestAWriteTakesItsOwnAcknowledgementAlone(t *testing.T) {
	t.Parallel()
	const subject = "$KV.marks.mark.owner.one"
	for name, c := range map[string]struct {
		read   uint64
		answer string
		stored uint64
	}{
		"its own":                          {4, `{"stream":"KV_marks","seq":5}`, 5},
		"a write that states no revision":  {0, `{"stream":"KV_marks","seq":1}`, 1},
		"one of another stream":            {4, `{"stream":"KV_leases","seq":5}`, 0},
		"one at the revision it has read":  {4, `{"stream":"KV_marks","seq":4}`, 0},
		"one below the revision it stated": {4, `{"stream":"KV_marks","seq":3}`, 0},
	} {
		stored, err := acknowledged(subject, c.read, []byte(c.answer))
		if stored != c.stored || IsOutage(err) != (c.stored == 0) || (err == nil) != (c.stored > 0) {
			t.Errorf("%s: %d, %v; want %d", name, stored, err, c.stored)
		}
	}
}
