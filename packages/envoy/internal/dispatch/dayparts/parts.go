// Package dayparts folds per-UTC-day series without reading their source populations.
package dayparts

import "time"

// Part is one series' part of one UTC day, Day the UTC midnight it starts at.
// Sum, Num, Den, Max and LastValue are nil where the part holds no such value.
// A builder fills the columns its series' fold reads: a sum N and Sum; a share N
// (the rows its denominator counts), Num and Den; a quantile N, Sum, Max and Samples,
// every value of the day. Counts are the named sub-counts a fold sums beside the value.
// LastValue is the value measured last and LastAt its moment, nil where LastValue is.
// LastRecordedAt and LastReading say which write stored it, by its recorded_at and id,
// which breaks a tie of two parts' LastAt for a last-value fold; they are nil and ""
// where the part records no write. ViaRepository is how many of the day's rows reached
// the part's project through a repository rather than an issue.
type Part struct {
	Series         string             `json:"series"`
	Day            time.Time          `json:"day"`
	N              int                `json:"n"`
	Sum            *float64           `json:"sum"`
	Num            *float64           `json:"num"`
	Den            *float64           `json:"den"`
	Max            *float64           `json:"max"`
	Samples        []float64          `json:"samples"`
	Counts         map[string]float64 `json:"counts"`
	LastValue      *float64           `json:"last_value"`
	LastAt         *time.Time         `json:"last_at"`
	LastRecordedAt *time.Time         `json:"last_recorded_at"`
	LastReading    string             `json:"last_reading"`
	ViaRepository  int                `json:"via_repository"`
}

// CountPart is a sum's part: count rows, with counts beside them.
func CountPart(day time.Time, series string, count int, counts map[string]float64) Part {
	sum := float64(count)
	return Part{Series: series, Day: day, N: count, Sum: &sum, Counts: counts}
}

// RatioPart is a share's part: numerator over denominator, N the rows the denominator counts.
func RatioPart(day time.Time, series string, numerator, denominator int, counts map[string]float64) Part {
	num, den := float64(numerator), float64(denominator)
	return Part{Series: series, Day: day, N: denominator, Num: &num, Den: &den, Counts: counts}
}

// SamplesPart is a quantile's part: every value of the day, with their count, sum and largest.
// The sum is taken in the order of samples.
func SamplesPart(day time.Time, series string, samples []float64, counts map[string]float64) Part {
	part := Part{Series: series, Day: day, N: len(samples), Samples: samples, Counts: counts}
	if part.Samples == nil {
		part.Samples = []float64{}
	}
	sum, largest := 0.0, 0.0
	for i, value := range samples {
		sum += value
		if i == 0 || value > largest {
			largest = value
		}
	}
	if len(samples) > 0 {
		part.Max = &largest
	}
	part.Sum = &sum
	return part
}

// Folded is one series' parts added up: how many parts were of the series (Parts, which is 0
// where none was), and their sums, numerators, denominators and counts.
type Folded struct {
	Parts         int
	Sum, Num, Den float64
	Counts        map[string]float64
}

// FoldSeries adds up the parts of series among parts, in the order parts are given.
func FoldSeries(parts []Part, series string) Folded {
	var f Folded
	for _, part := range parts {
		if part.Series != series {
			continue
		}
		f.Parts++
		f.Sum += ValueOrZero(part.Sum)
		f.Num += ValueOrZero(part.Num)
		f.Den += ValueOrZero(part.Den)
		for name, count := range part.Counts {
			if f.Counts == nil {
				f.Counts = map[string]float64{}
			}
			f.Counts[name] += count
		}
	}
	return f
}

// Share is the summed numerator over the summed denominator, nil when the denominator is 0.
func (f Folded) Share() *float64 {
	if f.Den == 0 {
		return nil
	}
	return new(f.Num / f.Den)
}

// ValueOrZero is *value, 0 where value is nil: a part's Sum, Num or Den as a fold adds it.
func ValueOrZero(value *float64) float64 {
	if value == nil {
		return 0
	}
	return *value
}

func Midnight(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}
