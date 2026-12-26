package main

import (
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
)

func main() {}

func consume[I ~func(func(string, adapter.Opener) bool)](seq I) {
	var opener contract.Opener
	for _, opener = range seq {
		opener.Open("envoy_ranged")
	}
}
