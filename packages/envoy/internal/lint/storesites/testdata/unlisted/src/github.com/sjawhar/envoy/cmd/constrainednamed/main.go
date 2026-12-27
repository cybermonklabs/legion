package main

import (
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
)

type first []adapter.Opener
type second []adapter.Opener
type alias = second

func main() {}

func consume[S first | alias](values S) {
	var opener contract.Opener
	for _, opener = range values {
		opener.Open("envoy_ranged")
	}
}
