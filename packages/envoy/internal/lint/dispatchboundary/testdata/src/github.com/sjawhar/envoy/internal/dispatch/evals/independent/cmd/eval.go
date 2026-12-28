package main

import (
	_ "github.com/cybermonklabs/legion/packages/envoy/cicase" // want "independent evaluation cannot import github.com/sjawhar/envoy/cicase"
	_ "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/evals/independent"
)

func main() {}
