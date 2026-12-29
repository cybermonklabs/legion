package main

import (
	"fmt"
	"strings"
)

type shapeProductionFlags struct {
	Reading     *productionFlags      `json:"reading"`
	NotCompared string                `json:"not_compared,omitempty"`
	Differences []shapeFlagDifference `json:"differences"`
}

type shapeFlagDifference struct {
	Name       string  `json:"name"`
	Production *string `json:"production"`
	Instance   *string `json:"instance"`
	Reason     string  `json:"reason"`
}

func renderProductionFlags(b *strings.Builder, sum shapesSummary) {
	b.WriteString("\n## Each run's database flags\n\nBefore any load, each run's instance is held, by the values in force in its own database, to production's flags as loadgen production-flags read them.\n")
	value := func(v *string, none string) string {
		if v == nil {
			return none
		}
		return strings.ReplaceAll(*v, "|", "\\|")
	}
	row := func(name string, r shapeRun) {
		p := r.ProductionFlags
		fmt.Fprintf(b, "\n%s, %s: ", name, r.Dir)
		switch {
		case p == nil || (p.Reading == nil && p.NotCompared == ""):
			b.WriteString("its " + shapeRecordFile + " holds no production_flags, so nothing records what its instance was held to.\n")
		case p.Reading == nil:
			b.WriteString("not held to production's: " + p.NotCompared + ".\n")
		case len(p.Differences) == 0:
			b.WriteString("production's, as read at " + stampUTC(p.Reading.ReadAt) + ".\n")
		default:
			b.WriteString("production's, as read at " + stampUTC(p.Reading.ReadAt) + ", but for:\n\n| Flag | Production | The instance | Why |\n| --- | --- | --- | --- |\n")
			for _, d := range p.Differences {
				fmt.Fprintf(b, "| %s | %s | %s | %s |\n", d.Name, value(d.Production, "none"), value(d.Instance, "not in force"), value(&d.Reason, ""))
			}
		}
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			row(s.Name, r)
		}
	}
	for _, c := range sum.Controls {
		row(c.Name, c.shapeRun)
	}
}
