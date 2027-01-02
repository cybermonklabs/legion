package corecmd

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

type routeCheckReport struct {
	Passed   bool     `json:"passed"`
	Reasons  []string `json:"reasons"`
	Unlisted []string `json:"unlisted"`
}

func runRouteCheck(ctx context.Context, x dispatchcli.Exec, declarations func() []tools.Declaration) error {
	docs := make(map[tools.Document]dispatchclient.Document, 2)
	var problems, unlisted []string
	for _, doc := range []tools.Document{tools.Public, tools.Internal} {
		body, served, err := x.OpenAPI(ctx, doc)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("%s: %v", doc, err))
		case !served:
			problems = append(problems, fmt.Sprintf("%s is not served.", doc))
		default:
			parsed, err := dispatchclient.ParseDocument(body)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", doc, err))
				continue
			}
			docs[doc] = parsed
		}
	}
	listed := 0
	for _, declaration := range declarations() {
		for _, step := range declaration.Steps {
			route := step.Route
			if route.Document == tools.Unlisted {
				unlisted = append(unlisted, route.Method+" "+route.Path)
				continue
			}
			listed++
			if document, ok := docs[route.Document]; ok {
				problems = append(problems, missingRouteMembers(document, route)...)
			}
		}
	}
	if listed == 0 {
		problems = append(problems, "UNKNOWN: no declared routes can be checked.")
	}
	slices.Sort(unlisted)
	unlisted = slices.Compact(unlisted)
	if len(problems) != 0 {
		slices.Sort(problems)
		problems = slices.Compact(problems)
		for _, route := range unlisted {
			problems = append(problems, "unlisted: "+route)
		}
		return clikit.Failure(clikit.Problem{Code: "ROUTE_CHECK_FAILED", Detail: strings.Join(problems, "\n")})
	}
	report := routeCheckReport{Passed: true, Reasons: []string{}, Unlisted: append([]string{}, unlisted...)}
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Checked %d declared steps against the server's OpenAPI documents.\n", listed)
	for _, route := range unlisted {
		fmt.Fprintln(&text, "unlisted:", route)
	}
	return x.Print(clikit.Check, append(body, '\n'), text.String())
}

func missingRouteMembers(document dispatchclient.Document, route tools.Route) []string {
	label := fmt.Sprintf("%s %s in %s", route.Method, route.Path, route.Document)
	operation, found := document.Operation(route.Method, route.Path)
	if !found {
		return []string{label + ": operation is missing."}
	}
	var missing []string
	for _, key := range route.QueryKeys {
		if !slices.Contains(operation.QueryKeys, key) {
			missing = append(missing, fmt.Sprintf("%s: query parameter %q is missing.", label, key))
		}
	}
	for _, member := range route.BodyMembers {
		if !slices.Contains(operation.BodyMembers, member) {
			missing = append(missing, fmt.Sprintf("%s: request body member %q is missing.", label, member))
		}
	}
	return missing
}
