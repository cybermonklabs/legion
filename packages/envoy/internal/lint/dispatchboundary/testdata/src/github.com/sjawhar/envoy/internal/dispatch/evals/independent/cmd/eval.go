package main

import (
	_ "github.com/sjawhar/envoy/cicase" // want "independent evaluation cannot import github.com/sjawhar/envoy/cicase"
	_ "github.com/sjawhar/envoy/internal/dispatch/evals/independent"
)

func main() {}
