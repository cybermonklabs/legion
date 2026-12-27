// Command dispatch calls the priority members' lock function in a command of its own.
package main

func exec(statement string) {}

func run() {
	exec("select public.PRIORITY_MEMBERS_LOCK ()") // want `^advisorylocks: run spells an advisory lock outside the registry \(internal/dispatch/store/advisorystore\): "select public\.PRIORITY_MEMBERS_LOCK \(\)"`
}

func main() { run() }
