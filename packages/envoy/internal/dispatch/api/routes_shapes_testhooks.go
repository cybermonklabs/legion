//go:build testhooks

package api

type publishFrameQuery struct {
	As     string `query:"as"`
	Before string `query:"before"`
}

type liveWritePauseQuery struct {
	Wait string `query:"wait"`
}

type socketPauseQuery struct {
	Wait string `query:"wait"`
}

type writePauseQuery struct {
	Wait string `query:"wait"`
}
