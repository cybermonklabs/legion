package main // want `roots: root holding cmd/tool internal/lib`

import "github.com/sjawhar/envoy/internal/lib"

func main() { lib.Append() }
