package api

import "golang.org/x/sync/semaphore"

type serverSourceMapsState struct {
	sourceMapReads *semaphore.Weighted
}
