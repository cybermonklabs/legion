package main

import (
	"fmt"
	"strings"
)

// writeShapeBackground posts what the load of a run's sessions and webhooks met: the size of the listener
// that took them, and what each background loop owed before and after the measured hour. The counts are
// readings, so a run that ends the hour behind says so here and stays judged by its lines alone.
func writeShapeBackground(b *strings.Builder, sum shapesSummary) {
	type posted struct {
		name string
		shapeRun
	}
	var all []posted
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			all = append(all, posted{s.Name, r})
		}
	}
	for _, c := range sum.Controls {
		all = append(all, posted{c.Name, c.shapeRun})
	}
	b.WriteString("\n## Listener of each run\n\nOne listener pod takes a run's sessions and webhooks.\n\n| Shape | Run | CPU | Memory |\n| --- | --- | --- | --- |\n")
	for _, p := range all {
		size := layoutListener{CPU: "not recorded", Memory: "not recorded"}
		if p.Listener != nil {
			size = *p.Listener
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s |\n", p.name, p.Dir, size.CPU, size.Memory)
	}
}
