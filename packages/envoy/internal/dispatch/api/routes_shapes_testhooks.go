//go:build testhooks

package api

// publishFrameQuery is POST /api/v1/agents/{session_id}/stream/_test/publish's query, and POST
// /api/v2/_test/agents/{session_id}/stream/publish's.
type publishFrameQuery struct {
	// As says what the posted bytes are: `replay` a transcript frame, `drop` an ended view,
	// `responder` the {"responding"} body; absent, one ordinary frame.
	As string `query:"as"`
}

// liveWritePauseQuery is the query of GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}
// and of GET /api/v2/_test/artifacts/{id}/live-write-pauses/{point}.
type liveWritePauseQuery struct {
	// Wait is how long to wait for a write to park, a positive Go duration such as "10s".
	Wait string `query:"wait"`
}
