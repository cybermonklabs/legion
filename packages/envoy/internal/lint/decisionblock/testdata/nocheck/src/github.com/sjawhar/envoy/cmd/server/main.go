// Command server holds an api whose route table the reader cannot read whole, which the root
// reports at its own package clause, since the function the reader misses has no place to name.
package main // want `^decisionblock: the route reader cannot read a declaration of package api \(package api declares no function declareRow`

import _ "github.com/sjawhar/envoy/internal/dispatch/api"

func main() {}
