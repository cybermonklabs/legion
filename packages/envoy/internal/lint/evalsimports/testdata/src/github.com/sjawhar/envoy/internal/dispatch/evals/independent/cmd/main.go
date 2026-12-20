// Command cmd prints the reading.
package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/evals/independent" // allowed: the reading itself
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"    // want `^evalsimports: the reading imports github\.com/sjawhar/envoy/internal/dispatch/legion/metrics, the computation it is compared with:`
)

func main() {
	fmt.Println(independent.Name(), metrics.Name)
}
