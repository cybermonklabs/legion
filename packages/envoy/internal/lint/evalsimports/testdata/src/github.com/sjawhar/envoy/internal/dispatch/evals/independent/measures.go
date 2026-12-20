package independent

import (
	. "github.com/sjawhar/envoy/internal/clock"        // want `^evalsimports: the reading imports github\.com/sjawhar/envoy/internal/clock, a package of this module:`
	"github.com/sjawhar/envoy/internal/dispatch/evals" // want `^evalsimports: the reading imports github\.com/sjawhar/envoy/internal/dispatch/evals, the computation it is compared with:`
)

// Measures names what the measures read.
var Measures = []string{Now, evals.Name}
