package main

import (
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
)

func main() {}

func consume[S ~[]contract.Opener](value adapter.Opener) {
	_ = S{0: value}
}
