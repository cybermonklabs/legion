// Package specgraph is logic over bytes. // want package:"reaches github.com/jackc/pgx/v5 github.com/sjawhar/envoy/internal/dispatch/api/apicode github.com/sjawhar/envoy/internal/dispatch/graphstore github.com/sjawhar/envoy/internal/dispatch/store github.com/sjawhar/envoy/internal/dispatch/store/storetest"
package specgraph

import (
	"strings" // allowed: the standard library reaches no refused package

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"        // want `^specgraphimports: specgraph imports github\.com/sjawhar/envoy/internal/dispatch/api/apicode, which reaches github\.com/sjawhar/envoy/internal/dispatch/api/apicode: specgraph is logic over bytes, which the spec-check command, Dispatch's importer and the pilot call, so it reaches no store, graphstore, api or pgx package$`
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apiwire"            // allowed: a path that only starts like api is no package below it
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes" // allowed: a package that reaches no refused package
	_ "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"       // want `^specgraphimports: specgraph imports github\.com/sjawhar/envoy/internal/dispatch/graphstore, which reaches github\.com/jackc/pgx/v5, github\.com/sjawhar/envoy/internal/dispatch/graphstore:`
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph/middle"   // want `^specgraphimports: specgraph imports github\.com/sjawhar/envoy/internal/dispatch/specgraph/middle, which reaches github\.com/sjawhar/envoy/internal/dispatch/store, github\.com/sjawhar/envoy/internal/dispatch/store/storetest:`
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/storefront"         // allowed: a path that only starts like store is no package below it
)

// Names joins what the package names.
func Names() string {
	_ = middle.Seed()
	return strings.Join([]string{string(apicode.Code("x")), apiwire.Name, notes.Title, storefront.Name}, " ")
}
