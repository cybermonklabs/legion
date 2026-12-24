package api

import "github.com/sjawhar/envoy/internal/dispatch/plantinert"

func closedPage(state string) error {
	return plantinert.AskPage(func() error { return refuseLateClosed(state) })
}
