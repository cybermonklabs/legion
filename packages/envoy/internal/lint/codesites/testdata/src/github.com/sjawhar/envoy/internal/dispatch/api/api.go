// Package api is another package than apicode, which the rule judges alone.
package api

func declare(skip int, name string) string { return name }

func both(name string) string { return declare(1, name) }

var x, y = both("X"), both("Y")
