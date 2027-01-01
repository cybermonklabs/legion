//go:build testhooks

package routing

func afterMount(mux Mux, row Row) {
	if recorder, ok := mux.(*RecordingMux); ok {
		recorder.RecordMount(row, callerPackage(3))
	}
}
