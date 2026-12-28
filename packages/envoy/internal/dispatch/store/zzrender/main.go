package main

import (
	"bytes"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	dir := "internal/dispatch/store/migrations/"
	for name, render := range map[string]func() ([]store.RowSecurityMigration, error){
		"graph keys": store.RowSecurityGraphKeyMigrations, "graph": store.RowSecurityGraphMigrations, "live": store.RowSecurityLiveMigrations, "content": store.RowSecurityContentMigrations,
		"mark end": func() ([]store.RowSecurityMigration, error) {
			m, err := store.RowSecurityMarkEndMigration()
			return []store.RowSecurityMigration{m}, err
		},
	} {
		all, err := render()
		if err != nil {
			fmt.Println(name, "FAILS", err)
			continue
		}
		wrote, same := 0, 0
		for _, m := range all {
			path := dir + m.Name + ".up.sql"
			old, err := os.ReadFile(path)
			if bytes.Equal(old, []byte(m.Up)) {
				same++
				continue
			}
			wrote++
			if name == "content" {
				fmt.Println("content differs:", m.Name, err)
				continue
			}
			if err := os.WriteFile(path, []byte(m.Up), 0o644); err != nil {
				panic(err)
			}
		}
		fmt.Println(name, "rendered", len(all), "changed", wrote, "same", same)
	}
}
