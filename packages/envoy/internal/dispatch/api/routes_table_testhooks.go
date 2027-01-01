//go:build testhooks

package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

func (s *server) routeRows() []core.RouteRow {
	refs := s.registeredRows()
	rows := make([]core.RouteRow, len(refs))
	for index, row := range refs {
		rows[index] = row.Row
	}
	return rows
}
