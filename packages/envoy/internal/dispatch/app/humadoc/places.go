package humadoc

import (
	_ "embed"
	"strings"
)

//go:embed huma-output-places.txt
var outputPlaces string

// Places are the places where a schema that both parts of the document hold may differ in what a
// client reads: a schema's name and the JSON pointer in it, one to a line of
// huma-output-places.txt.
func Places() []string { return strings.Fields(outputPlaces) }
