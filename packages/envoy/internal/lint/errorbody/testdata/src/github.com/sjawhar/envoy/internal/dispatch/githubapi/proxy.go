package githubapi

import "github.com/sjawhar/envoy/dispatchwire"

var refusal = dispatchwire.Problem{Code: "GITHUB_UPSTREAM"} // want "a refusal body built outside apirefusal's newBody"
