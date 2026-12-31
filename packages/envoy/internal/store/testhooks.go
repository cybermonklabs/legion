//go:build testhooks

package store

type markerCollectorHooks struct {
	afterScan func(*interestPass)
}

func (h markerCollectorHooks) scanned(pass *interestPass) {
	if h.afterScan != nil {
		h.afterScan(pass)
	}
}
