//go:build modellive

package changeplan_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func realCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatalf("build the catalogue of the served /api/v2 table: %v", err)
	}
	return catalogue
}

type routeLiveCase struct {
	ID      string `json:"id"`
	Words   string `json:"words"`
	Want    string `json:"want"`
	Path    string `json:"path"`
	Project string `json:"project"`
	Issue   string `json:"issue"`
}
