// Command seedmore writes the store by a statement of its own.
package main

func main() {
	exec := func(string, ...any) {}
	exec(`insert into graph_nodes (kind, id) values ($1, $2)`) // want `^indexwriters: cmd/seedmore/main\.go#main writes "insert into graph_nodes" and is in no register of the index passes`
}
