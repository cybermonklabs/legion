//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// A read that two block schema installs overtook, which a footnote parse or a version's block text
// answers with pmdoc.ErrSchemaChangedTwice, answers the read-again 503, not an internal error.
func TestAReadTwoInstallsOvertookAnswersTheReadAgain503(t *testing.T) {
	t.Parallel()
	for _, err := range []error{
		fmt.Errorf("read the footnotes of a document: %w", pmdoc.ErrSchemaChangedTwice),
		fmt.Errorf("read the blocks of version 2 of a document: %w", pmdoc.ErrSchemaChangedTwice),
	} {
		response := httptest.NewRecorder()
		(&core.Server{}).WriteHandlerError(response, httptest.NewRequest(http.MethodGet, "/api/v1/references", nil), err)
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), docs.ErrSchemaChangedDuringRead.Error()) {
			t.Errorf("%v answered %d %s, want 503 saying %q", err, response.Code, response.Body.String(), docs.ErrSchemaChangedDuringRead.Error())
		}
	}
}
