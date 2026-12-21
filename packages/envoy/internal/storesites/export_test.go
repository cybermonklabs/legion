package storesites

// SitesJSON is the bytes of sites.json, which TestTheListIsInItsCanonicalForm holds to Canonical.
func SitesJSON() []byte {
	data, err := files.ReadFile("sites.json")
	if err != nil {
		panic(err)
	}
	return data
}

// ParseRelease is R's read of data, for the test of a copy with fields Release does not know.
var ParseRelease = parseRelease
