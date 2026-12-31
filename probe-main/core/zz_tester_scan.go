//go:build testhooks

package core

// ZTesterScans gives the settings under which the server runs a search by meaning and one by words alone.
func ZTesterScans() (meaning, words []string) { return searchMeaningScan, searchKeywordScan }
