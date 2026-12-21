// Package helpers holds functions no summary keeps that run code outside the module: an exported
// one, which an importer's summary reads through Package.Unkept, through an unexported one, and
// an unexported one alone, which no importer can call.
package helpers // want `unkept Getenv: os\.Getenv func`

import "os"

func Getenv(name string) string { return lookup(name) }

func lookup(name string) string { return os.Getenv(name) }

func hostname() string {
	name, _ := os.Hostname()
	return name
}
