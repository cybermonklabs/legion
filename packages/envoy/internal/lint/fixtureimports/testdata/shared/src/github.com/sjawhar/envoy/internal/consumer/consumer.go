package consumer

import fixture "github.com/sjawhar/envoy/internal/dispatch/refs/refstest"

func Seed(exec func(string)) { fixture.Seed(exec) }
