//go:build ignore

package main

func rewriteLive() {}

func main() {
	rewriteLive() // allowed: a file the build leaves out whose package clause names another package
}
