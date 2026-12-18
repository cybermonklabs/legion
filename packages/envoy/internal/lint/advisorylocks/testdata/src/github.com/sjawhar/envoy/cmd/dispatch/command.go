// Command dispatch calls the owner lock's fleet function in a command of its own.
package main

func exec(statement string) {}

func run() {
	exec("select public.OWNER_LOCK_FLEET (600, 3600)") // want `^advisorylocks: run spells an advisory lock outside the registry \(internal/dispatch/store/advisorystore\): "select public\.OWNER_LOCK_FLEET \(600, 3600\)"`
}

func main() { run() }
