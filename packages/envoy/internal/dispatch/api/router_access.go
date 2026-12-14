package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PrivateBucketConfig crosses the router's composition boundary without exposing the bucket's
// access-write transaction logic.
type PrivateBucketConfig struct {
	bucket *access.Bucket
}

// NewPrivateBucketConfig keeps access writes on the same bucket startup reconciles.
func NewPrivateBucketConfig(bucket *access.Bucket) PrivateBucketConfig {
	return PrivateBucketConfig{bucket: bucket}
}

// RepositoryGate protects browser GitHub reads outside the API's viewer middleware. Hidden
// repositories must not reach the App's installation lookup; held reads must not follow redirects
// into another repository.
func (deps *Deps) RepositoryGate(ctx context.Context, login, repository string) (hidden, held bool, err error) {
	if deps.System == nil || deps.Store == nil {
		return true, true, nil
	}
	viewer, err := access.ResolveCaller(ctx, deps.System.Pool, model.BrowserActor(login))
	if err != nil {
		return false, false, fmt.Errorf("resolve the viewer of %s: %w", login, err)
	}
	if viewer.SeesEveryProject() {
		return false, false, nil
	}
	// GitHub accepts any case, but stored issue repositories and project defaults are lowercase.
	var visible bool
	if err := deps.Store.Pool.QueryRow(store.WithViewer(ctx, viewer), `select dispatch_repo_visible($1)`, strings.ToLower(repository)).Scan(&visible); err != nil {
		return false, false, fmt.Errorf("read whether %s sees %s: %w", login, repository, err)
	}
	return !visible, viewer.AnyPrivate || viewer.Restricted, nil
}
