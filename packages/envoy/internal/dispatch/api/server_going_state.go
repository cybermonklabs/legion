package api

// serverGoingState holds the going module's part of server.
type serverGoingState struct {
	// going is the action catalogue GET /api/v1/going/catalogue serves, and goingV2 the one GET
	// /api/v2/going-actions serves: the dispatch tools that write, each held to the rows of its
	// own version of the table this server mounts (going_catalogue.go).
	going   GoingCatalogue
	goingV2 GoingCatalogue
}

func registerGoingState(s *server, routes []apiRoute) {
	for _, version := range []apiVersion{apiV1, apiV2} {
		going, err := buildGoingCatalogue(routes, version)
		if err != nil {
			// A catalogue entry naming a row this table does not hold at its version or does not
			// class as a write, a placeholder no argument of the tool fills, or a relation named in
			// neither edge family, is refused rather than mounted (going_catalogue.go).
			panic("api.Register: the route table holds a row the going catalogue cannot hold: " + err.Error())
		}
		if version == apiV2 {
			s.goingV2 = going
		} else {
			s.going = going
		}
	}
}
