package humadoc

import (
	_ "embed"
	"strings"
)

//go:embed huma-output-places.txt
var outputPlaces string

// Places are the places where a schema that both parts of the document hold may differ in what a
// client reads. Each line of huma-output-places.txt is one: a schema's name with the JSON pointer in
// it, a space, and why the difference stands.
func Places() []string { return placesOf(outputPlaces) }

func placesOf(lines string) []string {
	var places []string
	for line := range strings.Lines(lines) {
		place, why, _ := strings.Cut(strings.TrimSpace(line), " ")
		if place == "" {
			continue
		}
		if why == "" {
			panic("huma-output-places.txt gives no reason for " + place)
		}
		places = append(places, place)
	}
	return places
}
