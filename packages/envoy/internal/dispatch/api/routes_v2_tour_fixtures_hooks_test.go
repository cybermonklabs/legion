//go:build testhooks

package api

func init() { routeTourTestHooks = true }

func (tour *routeTour) walking(table []apiRoute) *routeTour {
	tour.routes = v2BoundRoutes(table)
	return tour
}
