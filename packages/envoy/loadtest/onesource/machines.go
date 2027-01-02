package onesource

import (
	"math"
	"slices"
)

const (
	asFast       Word = "as fast for both builds"
	slowerHead   Word = "slower for the later build"
	fasterHead   Word = "faster for the later build"
	unknownSpeed Word = "nobody knows"
)

// These say why a verdict by time is none: the later build ran on a machine of another speed, or nobody knows on which.
const (
	FasterMachine  Word = "the later build ran on a faster machine, which a pass by time can come from"
	SlowerMachine  Word = "the later build ran on a slower machine, which a miss by time can come from"
	UnknownMachine Word = "nobody knows how fast the machines of both builds were"
)

var (
	otherwise = map[Word]Word{slowerHead: SlowerMachine, fasterHead: FasterMachine, unknownSpeed: UnknownMachine}
	uncertain = map[Word]Word{
		slowerHead:   "the later build ran on a slower machine, so what it misses by time alone decides nothing",
		fasterHead:   "the later build ran on a faster machine, so what it passes by time decides nothing",
		unknownSpeed: "nobody knows how fast the machines of both builds were, so no time decides anything",
	}
)

func speedOf(before, after float64) Word {
	switch {
	case before <= 0 || after <= 0 || math.IsInf(before, 1) || math.IsInf(after, 1):
		return unknownSpeed
	case after > (1+tenth)*before:
		return slowerHead
	case before > (1+tenth)*after:
		return fasterHead
	}
	return asFast
}

func bySpeed(verdicts []Verdict, machines Word) []Verdict {
	if machines == asFast {
		return verdicts
	}
	verdicts = slices.Clone(verdicts)
	for i, v := range verdicts {
		if !v.Timed || v.Open || v.By == byNothing || v.By == byNobody || v.By == byConfirmed || v.By == NoProcessors {
			continue
		}
		if v.Pass && machines != slowerHead || !v.Pass && machines != fasterHead && !v.morePages() {
			verdicts[i].By, verdicts[i].Pass, verdicts[i].Open = otherwise[machines], false, true
		}
	}
	return verdicts
}

func (v Verdict) morePages() bool {
	return slices.ContainsFunc(v.Requests, func(one Request) bool { return !one.Pass && one.PagesHead > (1+tenth)*one.PagesOriginal })
}
