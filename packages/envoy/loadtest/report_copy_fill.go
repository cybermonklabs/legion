package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

type copyFillTimes struct {
	BuildStartedAt *time.Time     `json:"build_started_at,omitempty"`
	ReadyAt        *time.Time     `json:"ready_at,omitempty"`
	Hours          *float64       `json:"hours,omitempty"`
	Spans          []copyFillSpan `json:"spans,omitempty"`
	Unread         string         `json:"unread,omitempty"`
}

type copyFillSpan struct {
	Name    string    `json:"name"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Seconds float64   `json:"seconds"`
}

func readStepCopyFill(step string) *copyFillTimes {
	rec, found, err := readStepFile[copyRecord](filepath.Join(step, copyRecordFile), "copy record", "a copy record", true)
	if err != nil {
		return &copyFillTimes{Unread: err.Error()}
	}
	if !found {
		return nil
	}
	fill := &copyFillTimes{ReadyAt: rec.ReadyAt}
	if built := rec.Source.BuildStartedAt; !built.IsZero() {
		fill.BuildStartedAt = &built
		if rec.ReadyAt != nil {
			hours := rec.ReadyAt.Sub(built).Hours()
			fill.Hours = &hours
		}
	}
	steps, found, err := readStepFile[copyStepsRecord](filepath.Join(step, copyStepsFile), "copy's steps", "a record of the copy's steps", true)
	switch {
	case err != nil:
		fill.Unread = err.Error()
	case !found:
		fill.Unread = "the step holds no " + copyStepsFile
	case steps.Unread != "":
		fill.Unread = copyStepsFile + " holds no steps: " + steps.Unread
	default:
		fill.Spans = copyFillSpans(rec, steps)
	}
	return fill
}

func copyFillSpans(rec copyRecord, steps copyStepsRecord) []copyFillSpan {
	var spans []copyFillSpan
	add := func(name string, from, to time.Time) {
		if !from.IsZero() && !to.IsZero() {
			spans = append(spans, copyFillSpan{Name: name, From: from, To: to, Seconds: to.Sub(from).Seconds()})
		}
	}
	at, before := rec.Source.BuildStartedAt, "from the build's start"
	for _, s := range steps.RestoreStages {
		add("restore: "+s.Name, s.StartedAt, s.EndedAt)
		at, before = s.EndedAt, "from the restore's end"
	}
	add(before+" to the multiply's start: the source's ranking, and the steps of up between", at, rec.StartedAt)
	at = rec.StartedAt
	for i := 0; i < len(steps.Steps); {
		first, j := steps.Steps[i], i
		for j < len(steps.Steps) && steps.Steps[j].Step == first.Step && steps.Steps[j].Replica == first.Replica {
			j++
		}
		name := "multiply: " + first.Step
		if first.Replica > 0 {
			name += fmt.Sprintf(" of replica %d", first.Replica)
		}
		switch {
		case first.Table == "":
		case j-i == 1:
			name += " (1 table)"
		default:
			name += fmt.Sprintf(" (%d tables)", j-i)
		}
		add(name, at, steps.Steps[j-1].DoneAt)
		at, i = steps.Steps[j-1].DoneAt, j
	}
	add("multiply: its counts after its last step", at, rec.FinishedAt)
	if rec.ReadyAt != nil {
		add("from the multiply's end to ready: the probe projects, seed-finish and the copy's ranking", rec.FinishedAt, *rec.ReadyAt)
	}
	return spans
}

func renderCopyFillMarkdown(b *strings.Builder, fill *copyFillTimes) {
	if fill == nil {
		return
	}
	fmt.Fprint(b, "\n## The copy's fill\n\n")
	if fill.Hours != nil {
		fmt.Fprintf(b, "From the build's start at %s to the copy ready at %s: %.2f h. Measured, not gated.\n",
			fill.BuildStartedAt.UTC().Format(time.RFC3339), fill.ReadyAt.UTC().Format(time.RFC3339), *fill.Hours)
	} else {
		fmt.Fprintf(b, "The whole fill is unmeasured: %s names no build start or no ready time.\n", copyRecordFile)
	}
	if fill.Unread != "" {
		fmt.Fprintf(b, "\nIts steps are unmeasured: %s.\n", fill.Unread)
	}
	if len(fill.Spans) == 0 {
		return
	}
	fmt.Fprint(b, "\n| Span | From | To | Duration |\n| --- | --- | --- | --- |\n")
	for _, s := range fill.Spans {
		fmt.Fprintf(b, "| %s | %s | %s | %s |\n", s.Name, s.From.UTC().Format(time.RFC3339), s.To.UTC().Format(time.RFC3339),
			time.Duration(s.Seconds*float64(time.Second)).Round(time.Second))
	}
}
