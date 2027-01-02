package main

import (
	"bufio"
	"cmp"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
)

// studentT holds the 97.5% points of Student's t for 1 to 30 degrees of freedom.
var studentT = []float64{
	12.706, 4.303, 3.182, 2.776, 2.571, 2.447, 2.365, 2.306, 2.262, 2.228, 2.201, 2.179, 2.160, 2.145, 2.131,
	2.120, 2.110, 2.101, 2.093, 2.086, 2.080, 2.074, 2.069, 2.064, 2.060, 2.056, 2.052, 2.048, 2.045, 2.042,
}

func meanRange(values []float64) (mean, half float64) {
	for _, value := range values {
		mean += value / float64(len(values))
	}
	if len(values) < 2 {
		return mean, math.Inf(1)
	}
	spread := 0.0
	for _, value := range values {
		spread += (value - mean) * (value - mean)
	}
	t := 1.96
	if len(values)-1 <= len(studentT) {
		t = studentT[len(values)-2]
	}
	return mean, t * math.Sqrt(spread/float64(len(values)-1)/float64(len(values)))
}

// bounds are the times that decide, in milliseconds: an edit's own time, and how much longer an
// upload may take than with the Go copy. The two kinds of uploads have none: they decide nothing.
var bounds = map[string]float64{"edit": 50, "upload": 10}

// noise is how many milliseconds the Go copy may differ from itself in a run that decides, where the
// value stands near its bound.
const noise = 10

// fullStarts is how many starts decide at the bound itself. Fewer decide only at half or twice it.
const fullStarts = 10

var takesLine = regexp.MustCompile(`ANSWERS kind=(\w+) doc=(\d+) .* only_go_takes=(\d+)$`)

var valueLine = regexp.MustCompile(`VALUE kind=(\w+) doc=(\d+) start=\d+ value=(\S+) control=(\S+)$`)

// tellVerdicts reads the values of many starts and judges each document by the mean's 95% range.
func tellVerdicts(from io.Reader) {
	type document struct {
		kind   string
		number int
	}
	values, controls := map[document][]float64{}, map[document][]float64{}
	onlyGo := map[document]int{}
	lines := bufio.NewScanner(from)
	lines.Buffer(make([]byte, 1<<20), 1<<24)
	for lines.Scan() {
		if found := takesLine.FindStringSubmatch(lines.Text()); found != nil {
			number, err := strconv.Atoi(found[2])
			check(err)
			count, err := strconv.Atoi(found[3])
			check(err)
			onlyGo[document{found[1], number}] += count
			continue
		}
		found := valueLine.FindStringSubmatch(lines.Text())
		if found == nil {
			continue
		}
		number, err := strconv.Atoi(found[2])
		check(err)
		value, err := strconv.ParseFloat(found[3], 64)
		check(err)
		control, err := strconv.ParseFloat(found[4], 64)
		check(err)
		key := document{found[1], number}
		values[key] = append(values[key], value)
		controls[key] = append(controls[key], control)
	}
	check(lines.Err())
	for _, key := range slices.SortedFunc(maps.Keys(values), func(a, b document) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.number, b.number))
	}) {
		mean, half := meanRange(values[key])
		control, controlHalf := meanRange(controls[key])
		if _, decides := bounds[key.kind]; !decides {
			tell("SHOWN", field{"kind", wordOf(key.kind)}, field{"doc", key.number}, field{"starts", len(values[key])}, field{"mean", mean}, field{"from", mean - half}, field{"to", mean + half},
				field{"control", control}, field{"control_from", control - controlHalf}, field{"control_to", control + controlHalf})
			continue
		}
		takes := onlyGo[key]
		verdict := word("undecided")
		below, above := bounds[key.kind], bounds[key.kind]
		if len(values[key]) < fullStarts {
			below, above = below/2, above*2
		}
		switch {
		case takes > 0:
			verdict = "no"
		case key.kind == "upload" && math.Abs(control) > max(noise, math.Abs(mean-bounds[key.kind])/10):
			verdict = "decides_nothing"
		case mean+half <= below:
			verdict = "yes"
		case mean-half > above:
			verdict = "no"
		}
		tell("VERDICT", field{"kind", wordOf(key.kind)}, field{"doc", key.number}, field{"starts", len(values[key])}, field{"mean", mean}, field{"from", mean - half}, field{"to", mean + half},
			field{"bound", bounds[key.kind]}, field{"control", control}, field{"control_from", control - controlHalf}, field{"control_to", control + controlHalf}, field{"only_go_takes", takes}, field{"verdict", verdict})
	}
}
