package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

type scheduleSegment struct {
	Factor    float64 `json:"factor"`
	DurationS float64 `json:"duration_s"`
}

func (s scheduleSegment) duration() time.Duration {
	return time.Duration(math.Round(s.DurationS * float64(time.Second)))
}

type schedule []scheduleSegment

type scheduleError struct {
	Item   string
	Reason string
}

func (e *scheduleError) Error() string {
	return fmt.Sprintf("-schedule: %q %s; give <factor>x:<duration>,..., such as 1x:60s,5x:60s,1x:120s", e.Item, e.Reason)
}

func parseSchedule(s string) (schedule, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var out schedule
	for item := range strings.SplitSeq(s, ",") {
		item = strings.TrimSpace(item)
		factorText, durText, ok := strings.Cut(item, ":")
		if !ok {
			return nil, &scheduleError{Item: item, Reason: "is not <factor>x:<duration>"}
		}
		factorText, durText = strings.TrimSpace(factorText), strings.TrimSpace(durText)
		number, isFactor := strings.CutSuffix(factorText, "x")
		if !isFactor {
			return nil, &scheduleError{Item: item, Reason: fmt.Sprintf("has factor %q, which does not end in x", factorText)}
		}
		f, err := strconv.ParseFloat(number, 64)
		if err != nil || !finite(f) || f <= 0 {
			return nil, &scheduleError{Item: item, Reason: fmt.Sprintf("has factor %q, which is not a number more than 0", number)}
		}
		d, err := time.ParseDuration(durText)
		if err != nil || d <= 0 {
			return nil, &scheduleError{Item: item, Reason: fmt.Sprintf("has duration %q, which is not a duration more than 0", durText)}
		}
		out = append(out, scheduleSegment{Factor: f, DurationS: d.Seconds()})
	}
	return out, nil
}

func (s schedule) String() string {
	items := make([]string, len(s))
	for i, seg := range s {
		items[i] = fmt.Sprintf("%gx:%gs", seg.Factor, seg.DurationS)
	}
	return strings.Join(items, ",")
}

func (s schedule) total() time.Duration {
	var t time.Duration
	for _, seg := range s {
		t += seg.duration()
	}
	return t
}

func (s schedule) lastDrop() int {
	for i := len(s) - 1; i > 0; i-- {
		if s[i].Factor < s[i-1].Factor {
			return i
		}
	}
	return 0
}

func (s schedule) meanFactor() float64 {
	var sum, total float64
	for _, seg := range s {
		sum += seg.Factor * seg.DurationS
		total += seg.DurationS
	}
	if total <= 0 {
		return 1
	}
	return sum / total
}

func (s schedule) maxFactor() float64 {
	if len(s) == 0 {
		return 1
	}
	m := 0.0
	for _, seg := range s {
		m = max(m, seg.Factor)
	}
	return m
}

type rateSegment struct {
	from time.Time
	rate float64
}

func ratePlan(base float64, start, winStart time.Time, s schedule) []rateSegment {
	plan := []rateSegment{{from: start, rate: base}}
	at := winStart
	for _, seg := range s {
		plan = append(plan, rateSegment{from: at, rate: base * seg.Factor})
		at = at.Add(seg.duration())
	}
	return plan
}

func minuteFactorSegments(factors []float64) schedule {
	out := make(schedule, len(factors))
	for i, f := range factors {
		out[i] = scheduleSegment{Factor: f, DurationS: 60}
	}
	return out
}

type groupSpan struct {
	Group           int
	Start, From, To time.Time
}

func groupJudged(groups int, window, warmup time.Duration) time.Duration {
	return (window - time.Duration(groups-1)*warmup) / time.Duration(groups)
}

func groupSpans(groups int, from, to time.Time, warmup time.Duration) []groupSpan {
	if groups == 0 {
		return nil
	}
	judged := groupJudged(groups, to.Sub(from), warmup)
	spans := make([]groupSpan, groups)
	for k := range spans {
		at := from.Add(time.Duration(k) * (judged + warmup))
		spans[k] = groupSpan{Group: k + 1, Start: at.Add(-warmup), From: at, To: at.Add(judged)}
	}
	spans[groups-1].To = to
	return spans
}

func scalePlan(plan, factors []rateSegment) []rateSegment {
	var out []rateSegment
	for i, j := 0, 0; ; {
		from := plan[i].from
		if factors[j].from.After(from) {
			from = factors[j].from
		}
		out = append(out, rateSegment{from: from, rate: plan[i].rate * factors[j].rate})
		moreI, moreJ := i+1 < len(plan), j+1 < len(factors)
		switch {
		case moreI && moreJ && plan[i+1].from.Equal(factors[j+1].from):
			i, j = i+1, j+1
		case moreI && (!moreJ || plan[i+1].from.Before(factors[j+1].from)):
			i++
		case moreJ:
			j++
		default:
			return out
		}
	}
}

func nextArrival(plan []rateSegment, t time.Time, e float64) (time.Time, bool) {
	i := 0
	for i+1 < len(plan) && !plan[i+1].from.After(t) {
		i++
	}
	for ; ; i++ {
		rate := plan[i].rate
		if i == len(plan)-1 {
			if rate <= 0 {
				return time.Time{}, false
			}
			return t.Add(time.Duration(e / rate * float64(time.Second))), true
		}
		end := plan[i+1].from
		if rate > 0 {
			if next := t.Add(time.Duration(e / rate * float64(time.Second))); next.Before(end) {
				return next, true
			}
			e = max(0, e-rate*end.Sub(t).Seconds())
		}
		t = end
	}
}
