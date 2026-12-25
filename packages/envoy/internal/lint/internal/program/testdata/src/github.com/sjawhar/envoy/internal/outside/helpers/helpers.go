// Package helpers holds functions no summary keeps that run code outside the module: an exported
// one, which an importer's summary reads through Package.Unkept, through an unexported one, and
// an unexported one alone, which no importer can call. It also holds functions no summary keeps
// that run nothing (Package.Idle): an exported one, and an exported method of an unexported type,
// which an importer's export data omits.
package helpers // want `unkept Getenv: os\.Getenv func` `idle Version` `idle window\.Seconds`

import "os"

func Getenv(name string) string { return lookup(name) }

func lookup(name string) string { return os.Getenv(name) }

func hostname() string {
	name, _ := os.Hostname()
	return name
}

func Version() string { return "1" }

type window struct{}

func (window) Seconds() int { return 30 }

func label() string { return "helpers" }
