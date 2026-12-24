package metricstest

import (
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/metrics"
)

type Row struct {
	Name  string
	Whole []string
}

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
