// Command dispatch is a server whose non-test files import no package api, so the program the rule
// reads serves no request.
package main // want `^fixtureimports: the rule reads no internal/dispatch/api in the server program, the packages cmd/dispatch's non-test files import, so it would pass by seeing nothing$`

func main() {}
