//go:build natslive

package markcheck

import "testing"

type ListenerOptions struct{}

type Listener struct{}

func (*Listener) MetricsURL() string { return "" }

func (r *Rig) StartListener(t *testing.T, member int, o ListenerOptions) *Listener { return &Listener{} }
