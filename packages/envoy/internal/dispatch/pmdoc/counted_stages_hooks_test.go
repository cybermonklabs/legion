//go:build testhooks

package pmdoc

func countedOwnWork() (parsed, rendered, updated, scanned uint64) {
	return ParseWork(), RenderWork(), UpdateWork(), ScanWork()
}
