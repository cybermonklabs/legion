//go:build testhooks

package routing

// MountRecorder is a Mux that keeps, for each Path mounted on it, the path's row and the package
// that mounted it.
type MountRecorder interface {
	RecordMount(row Row, mounterPackage string)
}

func afterMount(mux Mux, row Row) {
	if recorder, ok := mux.(MountRecorder); ok {
		recorder.RecordMount(row, callerPackage(3))
	}
}
