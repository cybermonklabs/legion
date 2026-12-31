//go:build testhooks && (!linux || !cgo)

package issues_test

import "github.com/sjawhar/envoy/internal/dispatch/eventidtest"

func walkProjectionSQL(sql string, visitor eventidtest.Visitor) error {
	return eventidtest.Walk(sql, visitor)
}
