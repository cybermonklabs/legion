//go:build !testhooks

package app_test

import "flag"

var updateFixtures = flag.Bool("update", false, "rewrite ../asof/testdata/absent-fields.json from the absent fields the composed routes declare")
