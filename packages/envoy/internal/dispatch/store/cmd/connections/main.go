package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

func main() {
	process := flag.Bool("process", false, "print store.ConnectionsPerProcess, the connection demand of a process that runs all roles at the default pool sizes")
	pools := flag.Bool("json", false, "print the pool table, each role word's lease callers and the demand of each query on stdin, as JSON")
	flag.Parse()
	switch {
	case *process:
		fmt.Println(store.ConnectionsPerProcess)
	case *pools:
		if err := writePools(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "connections:", err)
			os.Exit(1)
		}
	default:
		fmt.Println(testlimits.FullSizeServerConnections)
	}
}

var roleWords = [...]string{"api", "rooms", "worker", "api,rooms", "api,worker", "rooms,worker", "all"}

// query is a process's role words and the pool sizes it sets, by their DISPATCH_POOL_SIZE_
// setting; a pool it does not set keeps its default.
type query struct {
	Roles string         `json:"roles"`
	Sizes map[string]int `json:"sizes"`
}

type pool struct {
	Name         string         `json:"name"`
	Roles        string         `json:"roles"`
	Configurable bool           `json:"configurable"`
	Setting      string         `json:"setting"`
	Default      int            `json:"default"`
	Floor        int            `json:"floor"`
	Defaults     map[string]int `json:"defaults"`
}

type answer struct {
	ConnectionsPerProcess int            `json:"connectionsPerProcess"`
	Pools                 []pool         `json:"pools"`
	LeaseCallers          map[string]int `json:"leaseCallers"`
	Connections           []int          `json:"connections"`
}

func writePools(in io.Reader, out io.Writer) error {
	var queries []query
	if err := json.NewDecoder(in).Decode(&queries); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read the queries: %w", err)
	}
	masks := make(map[string]roles.Set, len(roleWords))
	for _, word := range roleWords {
		mask, err := roles.Parse(word)
		if err != nil {
			return err
		}
		masks[word] = mask
	}
	a := answer{ConnectionsPerProcess: store.ConnectionsPerProcess, LeaseCallers: make(map[string]int, len(masks)), Connections: []int{}}
	for word, mask := range masks {
		a.LeaseCallers[word] = store.LeaseCallersFor(mask)
	}
	for _, row := range store.PoolTable() {
		p := pool{Name: row.Name, Roles: row.Roles.String(), Configurable: row.Configurable, Setting: row.Setting,
			Default: row.Default, Floor: row.Floor, Defaults: make(map[string]int, len(masks))}
		for word, mask := range masks {
			p.Defaults[word] = row.DefaultFor(mask)
		}
		a.Pools = append(a.Pools, p)
	}
	for i, q := range queries {
		mask, err := roles.Parse(q.Roles)
		if err != nil {
			return fmt.Errorf("query %d: %w", i, err)
		}
		var sizes store.PoolSizes
		settings := sizes.Settings()
		for setting, size := range q.Sizes {
			at := slices.IndexFunc(settings[:], func(s store.PoolSizeSetting) bool { return s.Setting == setting })
			if at < 0 {
				return fmt.Errorf("query %d: no pool is set by %q", i, setting)
			}
			*settings[at].Size = &size
		}
		a.Connections = append(a.Connections, store.ConnectionsFor(mask, sizes))
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(a)
}
