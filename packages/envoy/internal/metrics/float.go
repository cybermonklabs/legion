package metrics

import (
	"bytes"
	"fmt"
	"math"
	"sync/atomic"
)

type FloatGauge struct {
	name string
	help string
	bits atomic.Uint64
}

func (r *Registry) NewFloatGauge(name, help string) *FloatGauge {
	g := &FloatGauge{name: name, help: help}
	r.register(g)
	return g
}

func (g *FloatGauge) Set(v float64) {
	if g == nil {
		return
	}
	g.bits.Store(math.Float64bits(v))
}

func (g *FloatGauge) series() Series { return Series{Name: g.name, Type: "gauge", Fixed: true} }

func (g *FloatGauge) write(w *bytes.Buffer) {
	writeType(w, g.name, g.help, "gauge")
	fmt.Fprintf(w, "%s %g\n", g.name, math.Float64frombits(g.bits.Load()))
}
