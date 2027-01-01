package metrics

import (
	"math"
	"slices"
	"time"
)

type dayPart struct {
	Series        string
	Day           time.Time
	Sum, Num, Den float64
	Samples       []float64
	Counts        map[string]float64
}

func countPart(day time.Time, series string, count int, counts map[string]float64) dayPart {
	return dayPart{Series: series, Day: day, Sum: float64(count), Counts: counts}
}

func ratioPart(day time.Time, series string, numerator, denominator int) dayPart {
	return dayPart{Series: series, Day: day, Num: float64(numerator), Den: float64(denominator)}
}

func samplesPart(day time.Time, series string, samples []float64, counts map[string]float64) dayPart {
	part := dayPart{Series: series, Day: day, Samples: samples, Counts: counts}
	for _, value := range samples {
		part.Sum += value
	}
	return part
}

type foldedParts struct {
	Parts         int
	Sum, Num, Den float64
	Counts        map[string]float64
}

func foldSeries(parts []dayPart, series string) foldedParts {
	folded := foldedParts{Counts: map[string]float64{}}
	for _, part := range parts {
		if part.Series != series {
			continue
		}
		folded.Parts++
		folded.Sum += part.Sum
		folded.Num += part.Num
		folded.Den += part.Den
		for name, count := range part.Counts {
			folded.Counts[name] += count
		}
	}
	return folded
}

func sortedSamples(parts []dayPart, series string) []float64 {
	var samples []float64
	for _, part := range parts {
		if part.Series == series {
			samples = append(samples, part.Samples...)
		}
	}
	slices.Sort(samples)
	return samples
}

func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := float64(len(sorted)-1) * q
	below := int(math.Floor(rank))
	above := min(below+1, len(sorted)-1)
	return round(sorted[below] + float64((sorted[above]-sorted[below])*(rank-float64(below))))
}
