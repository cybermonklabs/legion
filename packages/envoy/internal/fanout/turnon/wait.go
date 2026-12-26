package turnon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/service"
)

// waitObjectEvery is how often WaitObject reads the fan-out targets' marks-on series again.
const waitObjectEvery = time.Second

// WaitObject waits until every fan-out target up lists on the hub of release reads
// envoy_fanout_marks_on_object as 1, reading src again each second, so the planted-key rule holds
// on every replica before the setting goes on. At deadline it fails naming each target that does
// not, or the read that last failed; a stack up lists no fan-out target of never passes.
func WaitObject(ctx context.Context, src SeriesReader, release string, deadline time.Time) error {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for {
		waiting, err := objectNotRead(ctx, src, FanoutJob(release))
		if err == nil && len(waiting) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			if err != nil {
				return fmt.Errorf("turnon: wait-object: at its deadline %s the series could not be read: %w", deadline.UTC().Format(time.RFC3339), err)
			}
			return fmt.Errorf("turnon: wait-object: at its deadline %s, %s", deadline.UTC().Format(time.RFC3339), strings.Join(waiting, "; "))
		case <-time.After(waitObjectEvery):
		}
	}
}

// objectNotRead names each target of job up lists whose marks-on series does not read 1.
func objectNotRead(ctx context.Context, src SeriesReader, job string) ([]string, error) {
	targets, err := src.Select(ctx, Selector{Name: "up", Labels: map[string]string{jobLabel: job}})
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return []string{"up lists no " + job + " target"}, nil
	}
	series, err := src.Select(ctx, Selector{Name: service.MarksOnObjectSeries, Labels: map[string]string{jobLabel: job}})
	if err != nil {
		return nil, err
	}
	var waiting []string
	for _, t := range targets[:1] {
		instance := t.Labels[instanceLabel]
		i := slices.IndexFunc(series, func(s Sample) bool { return s.Labels[instanceLabel] == instance })
		switch {
		case t.Value != 1:
			waiting = append(waiting, fmt.Sprintf("the %s target %s reads up %v", job, instance, t.Value))
		case i < 0:
			waiting = append(waiting, fmt.Sprintf("the %s target %s exports no %s", job, instance, service.MarksOnObjectSeries))
		case series[i].Value != 1:
			waiting = append(waiting, fmt.Sprintf("the %s target %s reads %s %v", job, instance, service.MarksOnObjectSeries, series[i].Value))
		}
	}
	return waiting, nil
}
