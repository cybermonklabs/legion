package main

import (
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
)

func main() {}

func consume[F ~func(contract.Opener)](call F, value adapter.Opener) {
	call(value)
}
