// Package metricstest checks the series a registry serves against an inventory a test writes:
// the metrics the test selects by name, with the labels it keeps whole for each, and the
// histograms whose maximum gauges it requires. Its checks read the registry only through
// Registry.Series, so they check what the registry declares and its samples carry, and nothing a
// test lists in their place. They check no series the test does not select. ServedSeries reads a
// program's /metrics answer as the lines of a served-series list, the inventory of every series
// the program serves.
package metricstest

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// Row selects one metric by name and opts its labels into whole-value collection instead of a
// finite list. Only plugin, plugin_version, event and hook may be kept whole, and only by opt-in
// on that metric's row. Every other label takes its values from a finite list.
type Row struct {
	Name  string
	Whole []string
}

// CheckLabels is an error naming each way the metrics rows select break the rows, or nil.
//
// Each row's metric is one the registry serves once, and one no other row selects. Each label
// with a list holds metrics.Other, so a value outside the list is counted rather than dropped.
// Each label with no list is one its row keeps whole, and each label a row keeps whole is one its
// metric carries with no list. A metric that is not fixed writes whatever labels its callers
// pass, and Registry.Series names only the labels its samples carry at the read, so none of its
// labels is bounded: its row must keep a label whole, and a sample must carry each one, so that a
// metric counted nowhere yet cannot pass.
func CheckLabels(r *metrics.Registry, rows ...Row) error {
	index := indexSeries(r.Series())
	var errs []error
	for _, row := range rows {
		s, err := index.pick(row.Name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, l := range s.Labels {
			switch {
			case len(l.Values) > 0 && !slices.Contains(l.Values, metrics.Other):
				errs = append(errs, fmt.Errorf("%s: the list of its label %q holds no %q", s.Name, l.Name, metrics.Other))
			case len(l.Values) == 0 && !slices.Contains(row.Whole, l.Name):
				errs = append(errs, fmt.Errorf("%s: its label %q has no list, and its row does not keep it whole", s.Name, l.Name))
			}
		}
		for _, name := range row.Whole {
			switch name {
			case "plugin", "plugin_version", "event", "hook":
			default:
				errs = append(errs, fmt.Errorf("%s: its row cannot keep the label %q whole", s.Name, name))
				continue
			}
			if !slices.ContainsFunc(s.Labels, func(l metrics.Label) bool { return l.Name == name && len(l.Values) == 0 }) {
				errs = append(errs, fmt.Errorf("%s: its row keeps the label %q whole, and no sample carries that label with no list", s.Name, name))
			}
		}
		if !s.Fixed && len(row.Whole) == 0 {
			errs = append(errs, fmt.Errorf("%s: it is not fixed, so it writes whatever labels its callers pass, and its row keeps no label whole", s.Name))
		}
	}
	return errors.Join(errs...)
}

// CheckMaxGauges reports an error for each selected histogram that lacks a matching maximum
// gauge, or nil. Each histogram must be registered and selected once, beside one gauge
// <name>_max. Their fixed/dynamic schemas, label names and finite value sets must match,
// regardless of declaration order.
func CheckMaxGauges(r *metrics.Registry, histograms ...string) error {
	index := indexSeries(r.Series())
	var errs []error
	for _, name := range histograms {
		h, err := index.pick(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if h.Type != "histogram" {
			errs = append(errs, fmt.Errorf("%s is a %s, not a histogram", name, h.Type))
			continue
		}
		m, err := index.one(name + "_max")
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		case m.Type != "gauge":
			errs = append(errs, fmt.Errorf("%s: %s is a %s, not a gauge", name, m.Name, m.Type))
		case m.Fixed != h.Fixed:
			errs = append(errs, fmt.Errorf("%s: %s and its histogram have different fixed/dynamic schemas", name, m.Name))
		case !sameLabels(m.Labels, h.Labels):
			errs = append(errs, fmt.Errorf("%s: the labels of %s are %v, not its %v", name, m.Name, m.Labels, h.Labels))
		}
	}
	return errors.Join(errs...)
}

// ServedSeries is the served-series list of a /metrics answer, sorted: each # TYPE line, and the
// series of each sample that carries labels, its name and labels without its value. A sample with
// no label is left out. It is an error for a sample line with no value and for an answer that gives
// the list no line.
func ServedSeries(body string) ([]string, error) {
	var served []string
	for line := range strings.Lines(body) {
		switch line = strings.TrimSpace(line); {
		case strings.HasPrefix(line, "# TYPE "):
			served = append(served, line)
		case line != "" && !strings.HasPrefix(line, "#"):
			value := strings.LastIndexByte(line, ' ')
			if value < 0 {
				return nil, fmt.Errorf("the sample line %q has no value", line)
			}
			if series := line[:value]; strings.HasSuffix(series, "}") {
				served = append(served, series)
			}
		}
	}
	if len(served) == 0 {
		return nil, errors.New("the answer holds no # TYPE line and no sample with labels")
	}
	slices.Sort(served)
	return served, nil
}

type descriptorIndex map[string]struct {
	series   metrics.Series
	count    int
	selected bool
}

func indexSeries(series []metrics.Series) descriptorIndex {
	index := make(descriptorIndex, len(series))
	for _, s := range series {
		d := index[s.Name]
		d.series = s
		d.count++
		index[s.Name] = d
	}
	return index
}

func (index descriptorIndex) pick(name string) (metrics.Series, error) {
	d := index[name]
	if d.selected {
		return metrics.Series{}, fmt.Errorf("the inventory selects %s twice", name)
	}
	d.selected = true
	index[name] = d
	return index.one(name)
}

func (index descriptorIndex) one(name string) (metrics.Series, error) {
	d := index[name]
	switch d.count {
	case 0:
		return metrics.Series{}, fmt.Errorf("the registry serves no series %s", name)
	case 1:
		return d.series, nil
	default:
		return metrics.Series{}, fmt.Errorf("the registry serves %d series named %s", d.count, name)
	}
}

func sameLabels(a, b []metrics.Label) bool {
	if len(a) != len(b) {
		return false
	}
	for _, label := range a {
		i := slices.IndexFunc(b, func(other metrics.Label) bool { return label.Name == other.Name })
		if i < 0 || len(label.Values) != len(b[i].Values) {
			return false
		}
		for _, value := range label.Values {
			if !slices.Contains(b[i].Values, value) {
				return false
			}
		}
	}
	return true
}
