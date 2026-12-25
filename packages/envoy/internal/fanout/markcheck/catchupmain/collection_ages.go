//go:build !natslive

package main

import (
	"errors"

	"github.com/sjawhar/envoy/internal/catchup"
)

// setCollectionAges refuses any age other than R7's: only a build with the tag natslive holds
// catch-up's setter of the collection's ages.
func setCollectionAges(_ *catchup.Config, ages catchup.CollectionAges) error {
	if ages != (catchup.CollectionAges{}) {
		return errors.New("the -collection-* flags need a build with the natslive tag")
	}
	return nil
}
