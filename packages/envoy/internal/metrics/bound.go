package metrics

import (
	"encoding/binary"
	"log/slog"
	"strings"
	"sync"
)

// BoundLabel names a label and its accepted form. Fixed labels come from code, not clients.
type BoundLabel struct {
	Name  string
	Form  func(string) bool
	Fixed bool
}

// LabelBound shares admitted label combinations across metrics. Form failures replace only the
// offending label; combinations beyond the limit replace only client-chosen labels. The combination
// whose client-chosen labels are all Other is excluded from the limit. The table warns once, at its
// first combination past the limit: a form failure already shows as Other in its own label, and
// must not use up the warning that tells an operator the table is full.
type LabelBound struct {
	labels []BoundLabel
	names  []string
	limit  int
	mu     sync.Mutex
	held   map[string]struct{}
	warned bool
}

// LabelBound returns the shared table for these ordered label names. Callers that share labels
// must declare them through one helper with the same forms and limit; the registry does not merge
// incompatible policies. The first declaration owns the table for the registry's lifetime.
func (r *Registry) LabelBound(limit int, labels ...BoundLabel) *LabelBound {
	names := make([]string, len(labels))
	for i, label := range labels {
		names[i] = label.Name
	}
	key := strings.Join(names, ",")
	r.mu.Lock()
	defer r.mu.Unlock()
	if b := r.bounds[key]; b != nil {
		return b
	}
	b := &LabelBound{labels: labels, names: names, limit: limit, held: map[string]struct{}{}}
	if r.bounds == nil {
		r.bounds = make(map[string]*LabelBound)
	}
	r.bounds[key] = b
	return b
}

// Admit rewrites values in place for metric and returns them, in the bound's label order. Its first
// refusal past the limit logs the metric and original values, each cut to 64 bytes, once for the
// shared table.
func (b *LabelBound) Admit(metric string, values ...string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var invalid uint64
	var buf [256]byte
	key := buf[:0]
	other := true
	for i, value := range values {
		if form := b.labels[i].Form; form != nil && !form(value) {
			invalid |= 1 << i
			value = Other
		}
		if !b.labels[i].Fixed {
			other = other && value == Other
		}
		key = binary.AppendUvarint(key, uint64(len(value)))
		key = append(key, value...)
	}
	_, held := b.held[string(key)]
	overflow := !other && !held && len(b.held) >= b.limit
	if !overflow && !other && !held {
		b.held[string(key)] = struct{}{}
	}
	if overflow && !b.warned {
		b.warned = true
		slog.Warn("envoy metric label values counted as other", slog.String("metric", metric), slog.String("cause", "limit"), slog.Group("refused", b.refused(values)...))
	}
	for i := range values {
		if overflow && !b.labels[i].Fixed || invalid&(1<<i) != 0 {
			values[i] = Other
		}
	}
	return values
}

func (b *LabelBound) refused(values []string) []any {
	attrs := make([]any, len(values))
	for i, value := range values {
		attrs[i] = slog.String(b.names[i], value[:min(len(value), 64)])
	}
	return attrs
}
