package usescgo

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/planted/cg"
)

func Print() string { cg.Take(); return fmt.Sprintf("%s", cg.Number()) }
