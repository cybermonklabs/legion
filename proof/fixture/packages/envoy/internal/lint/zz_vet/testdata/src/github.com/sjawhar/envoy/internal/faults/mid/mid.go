package mid

import "github.com/sjawhar/envoy/internal/faults/lib"

func Logf(format string, args ...any) string { return lib.LogfL(format, args...) }

func New() *lib.TypeL { return &lib.TypeL{} }
