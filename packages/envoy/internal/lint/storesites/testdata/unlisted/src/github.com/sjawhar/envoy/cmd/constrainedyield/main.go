package main

import (
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
)

func main() {}

func consume[Y ~func(adapter.Opener) bool](seq func(Y)) {
	var opener contract.Opener
	for opener = range seq {
		opener.Open("envoy_ranged")
	}
}
