package metrics

import (
	"bytes"
	"fmt"
	"math"
	"sync/atomic"
)

// FloatGauge is a gauge whose value is a float, for seconds and timestamps, which a Gauge's
// integer would cut to whole units. It reads 0 until it is set, and a scrape writes the value in
// the fewest digits that read back as it exactly.
type FloatGauge struct {
	name string
	help string
	bits atomic.Uint64
}

// NewFloatGauge creates, registers, and returns a new float gauge.
func (r *Registry) NewFloatGauge(name, help string) *FloatGauge {
	g := &FloatGauge{name: name, help: help}
	r.register(g)
	return g
}

// Set stores v as the current gauge value. A nil gauge stores nothing, as a nil Gauge does.
func (g *FloatGauge) Set(v float64) {
	if g == nil {
		return
	}
	g.bits.Store(math.Float64bits(v))
}

// Raise stores v unless the current value is higher. A nil gauge stores nothing.
func (g *FloatGauge) Raise(v float64) {
	if g == nil {
		return
	}
	for {
		old := g.bits.Load()
		if math.Float64frombits(old) >= v || g.bits.CompareAndSwap(old, math.Float64bits(v)) {
			return
		}
	}
}

func (g *FloatGauge) series() Series { return Series{Name: g.name, Type: "gauge", Fixed: true} }

func (g *FloatGauge) write(w *bytes.Buffer) {
	writeType(w, g.name, g.help, "gauge")
	fmt.Fprintf(w, "%s %g\n", g.name, math.Float64frombits(g.bits.Load()))
}
