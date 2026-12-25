//go:build natslive

package main

import "github.com/sjawhar/envoy/internal/catchup"

// setCollectionAges runs config's collection at ages, each zero at R7's value
// (catchup.SetCollectionAges), so the rig's catch-up collects a retired context's head within a
// case.
func setCollectionAges(config *catchup.Config, ages catchup.CollectionAges) error {
	catchup.SetCollectionAges(config, ages)
	return nil
}
