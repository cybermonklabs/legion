//go:build testhooks

package delivery_test

import (
	"strings"
)

func listenerLookupPath(target string) string {
	if role, isRole := strings.CutPrefix(target, "role:"); isRole {
		return "/v1/roles/" + role
	}
	return "/v1/registry/" + strings.TrimPrefix(target, "session:")
}
