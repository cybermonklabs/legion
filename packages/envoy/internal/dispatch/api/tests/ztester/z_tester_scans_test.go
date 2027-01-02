//go:build testhooks

package ztester_test

import "github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

func zScans() (meaning, words []string) {
	return *searchkit.SearchMeaningScanForTest, *searchkit.SearchKeywordScanForTest
}
