// Package independent is the reading, which imports a computation it is compared with (the
// plant), one below another, the evals package itself, another package of the module, and
// packages of no concern to the rule.
package independent

import (
	"strings" // allowed: the standard library is no package of this module

	"github.com/sjawhar/envoy/internal/dispatch/evalsother"                    // want `^evalsimports: the reading imports github\.com/sjawhar/envoy/internal/dispatch/evalsother, a package of this module:`
	_ "github.com/sjawhar/envoy/internal/dispatch/legion/metrics"              // want `^evalsimports: the reading imports github\.com/sjawhar/envoy/internal/dispatch/legion/metrics, the computation it is compared with: a reading that shares the code it checks can never disagree with it, so it imports no package of this module but github\.com/sjawhar/envoy/internal/dispatch/evals/independent$`
	facts "github.com/sjawhar/envoy/internal/dispatch/legionfacts/independent" // want `^evalsimports: the reading imports github\.com/sjawhar/envoy/internal/dispatch/legionfacts/independent, the computation it is compared with:`
	"github.com/sjawhar/envoy2/wire"                                           // allowed: a module whose path only starts like this one's
)

// Name joins what the reading names.
func Name() string {
	return strings.Join([]string{facts.Name, evalsother.Name, wire.Name}, " ")
}
