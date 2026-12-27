// Command dispatch is the server, the one root of the rule.
package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist/issuestore" // want `^fixtureimports: the server program imports internal/dispatch/issuelist/issuestore, which declares functions in the directory of internal/dispatch/issuelist/issuestore/seed\.go, a writer issuecolumns\.Writers exempts as imported by no package of the server`
)

func main() {
	api.Serve()
	issuestore.SeedIssues()
}
