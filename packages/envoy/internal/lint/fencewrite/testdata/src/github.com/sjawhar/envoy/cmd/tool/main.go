// Command tool is a main package whose closure holds package api, a root of the rule.
package main

import (
	_ "github.com/sjawhar/envoy/internal/dispatch/api"
	_ "github.com/sjawhar/envoy/internal/dispatch/startup"
)

func main() {}
