package topology

import (
	"math/big"
)

// SubjectCount is the store's subject count at ten times today's load, with its source: the
// stream's message-count limit where it has one; else the count its row states (Subjects); else,
// for a store production holds, ten times its measured subject count, or the messages its Sizing's
// rates write in their hold at ten times where that is larger; else, for a new store, its byte
// limit ÷ the mean size of the messages its Sizing counts, rounded up. Where an input it needs is
// owed and the row's declared byte limit is a placeholder below what its stated terms hold
// (StatedLimit), the count is the messages those terms count, the least the row states; else its
// declared byte limit ÷ their mean size. whole is false while a number that the count needs is owed:
// the count is then a lower bound.
func (s Store) SubjectCount() (count Number, whole bool) {
	name, config := s.Name(), s.Config()
	if config.MaxMsgs > 0 {
		return Number{Value: big.NewInt(config.MaxMsgs).String(), Source: name + "'s message-count limit, max_msgs"}, true
	}
	totals := s.Sizing.totals()
	if s.Subjects != nil {
		return *s.Subjects, !totals.owes
	}
	if m := s.Measured; m != nil {
		measured := new(big.Int).Mul(new(big.Int).SetUint64(m.Subjects), big.NewInt(10))
		count = Number{
			Value:  measured.String(),
			Source: "ten times " + name + "'s largest subject count in the 7 days before " + m.EvaluatedAt.Format("2006-01-02T15:04:05Z") + " (testdata/measured-2026-12-10.json)",
		}
		if rates := ceil(totals.rateMessages); rates.Cmp(measured) > 0 {
			count = Number{Value: rates.String(), Source: "the messages " + name + "'s Sizing's rates write in their hold at ten times, above ten times its measured subject count"}
		}
		return count, !totals.owesRate
	}
	stated := ceil(totals.messages)
	value := stated
	if totals.bytes.Sign() > 0 {
		messages := new(big.Rat).Mul(big.NewRat(max(config.MaxBytes, 0), 1), totals.messages)
		value = ceil(messages.Quo(messages, totals.bytes))
	}
	count = Number{Value: value.String(), Source: name + "'s byte limit ÷ the mean size of the " + stated.String() + " messages its Sizing counts, rounded up"}
	switch {
	case s.Sizing == nil:
		count.Source = name + "'s row states no input but a byte limit, so no mean message size"
	case totals.owes && s.StatedLimit() > config.MaxBytes:
		count.Value = stated.String()
		count.Source = "the " + stated.String() + " messages " + name + "'s stated terms count, more than its placeholder byte limit holds; a lower bound until its owed terms land"
	case totals.owes:
		count.Source = name + "'s byte limit ÷ the mean size of the " + stated.String() + " messages its stated terms count, rounded up; a lower bound until its owed terms land"
	}
	return count, s.Sizing != nil && !totals.owes
}

// StatedLimit is the byte limit the row's stated terms give by the table's rule: their bytes at
// ten times ÷ 0.5, rounded up to a whole MiB. Owed terms add nothing, so for a row whose input is
// owed it is a lower bound.
func (s Store) StatedLimit() int64 {
	mibs := new(big.Rat).Mul(s.Sizing.totals().bytes, big.NewRat(2, 1))
	return ceil(mibs.Quo(mibs, big.NewRat(1<<20, 1))).Int64() << 20
}

type sizingTotals struct {
	bytes, messages, rateMessages *big.Rat
	owes, owesRate                bool
}

// totals is what the Sizing's stated terms hold at ten times: their bytes, their messages, the
// messages of its terms that state a rate, and whether a number is owed, one of a term that states a
// rate among them.
func (z *Sizing) totals() sizingTotals {
	t := sizingTotals{bytes: new(big.Rat), messages: new(big.Rat), rateMessages: new(big.Rat)}
	if z == nil {
		return t
	}
	for _, term := range z.Terms {
		owes := false
		number := func(n *Number) *big.Rat {
			if n == nil {
				return big.NewRat(1, 1)
			}
			value, ok := new(big.Rat).SetString(n.Value)
			if !ok {
				owes = true
				return nil
			}
			return value
		}
		size, history := number(&term.Size), number(term.History)
		var count *big.Rat
		if term.Rate != nil {
			rate, hold := number(&term.Rate.Number), number(term.Hold)
			if rate != nil && hold != nil {
				if term.Rate.Basis == Today {
					rate.Mul(rate, big.NewRat(10, 1))
				}
				count = rate.Mul(rate, hold)
			}
		} else {
			count = number(term.Count)
		}
		if count != nil && history != nil {
			count.Mul(count, history)
			t.messages.Add(t.messages, count)
			if term.Rate != nil {
				t.rateMessages.Add(t.rateMessages, count)
			}
			if size != nil {
				t.bytes.Add(t.bytes, new(big.Rat).Mul(size, count))
			}
		}
		t.owes = t.owes || owes
		t.owesRate = t.owesRate || owes && term.Rate != nil
	}
	return t
}

func ceil(r *big.Rat) *big.Int {
	q, m := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if m.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}
