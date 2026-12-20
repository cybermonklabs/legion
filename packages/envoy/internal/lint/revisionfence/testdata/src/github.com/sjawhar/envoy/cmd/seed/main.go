// Command seed writes a revision outside the fence.
package main

func main() {
	exec := func(string, ...any) {}
	exec(`update document_block_versions set version = 3 where artifact_id = $1`) // want `^revisionfence: cmd/seed/main\.go writes a revision into document_block_versions in func main, outside the fenced writer`
}
