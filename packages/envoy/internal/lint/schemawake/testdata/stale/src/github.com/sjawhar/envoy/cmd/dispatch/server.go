// Command dispatch has no main.go.
package main // want `^schemawake: cmd/dispatch has no main\.go, the file that registers the block schema's wake and runs its installer$`

func main() {}
