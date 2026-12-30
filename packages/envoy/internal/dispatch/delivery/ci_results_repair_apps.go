package delivery

import "context"

func (r *CIResultsRepair) checkApp(ctx context.Context) {
	CheckProjectAppCoverage(ctx, r.clock(), r.Pool, r.GitHub, r.Logger, "dispatch: CI-results repair")
}

func (r *CIResultsRepair) projectDefaults(ctx context.Context) ([]string, error) {
	return projectDefaults(ctx, r.Pool)
}
