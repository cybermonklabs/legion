package deploymentpools

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchsettings/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/testcheckout"
)

const poolsFile = "packages/envoy/infra/gcp/testdata/dispatch-pools.json"

const sharedSetting = "DISPATCH_POOL_SIZE_SHARED"

var update = flag.Bool("update", false, "rewrite "+poolsFile+" rather than compare with it")

type pools struct {
	ConnectionsPerProcess int                  `json:"connections_per_process"`
	Table                 []pool               `json:"table"`
	Roles                 map[string]roleSizes `json:"roles"`
	Connections           map[string]int       `json:"connections"`
}

type pool struct {
	Name         string `json:"name"`
	Roles        string `json:"roles"`
	Configurable bool   `json:"configurable"`
	Setting      string `json:"setting"`
	Default      int    `json:"default"`
	Floor        int    `json:"floor"`
}

type roleSizes struct {
	Defaults map[string]int `json:"defaults"`
	Floors   map[string]int `json:"floors"`
}

func (p *pools) count(set roles.Set, sizes map[string]int) {
	var chosen store.PoolSizes
	for _, setting := range chosen.Settings() {
		if size, ok := sizes[setting.Setting]; ok {
			*setting.Size = &size
		}
	}
	key := set.String()
	for _, setting := range slices.Sorted(maps.Keys(sizes)) {
		key += fmt.Sprintf(" %s=%d", setting, sizes[setting])
	}
	p.Connections[key] = store.ConnectionsFor(set, chosen)
}

func dispatchsPools() pools {
	written := pools{ConnectionsPerProcess: store.ConnectionsPerProcess, Roles: map[string]roleSizes{}, Connections: map[string]int{}}
	table := store.PoolTable()
	for _, row := range table {
		written.Table = append(written.Table, pool{row.Name, row.Roles.String(), row.Configurable, row.Setting, row.Default, row.Floor})
	}
	for set := roles.Set(1); set <= roles.All; set++ {
		sizes := roleSizes{Defaults: map[string]int{}, Floors: map[string]int{}}
		written.count(set, nil)
		for _, row := range table {
			if !row.Configurable {
				continue
			}
			sizes.Defaults[row.Setting], sizes.Floors[row.Setting] = row.DefaultFor(set), row.FloorFor(set)
			if set&row.Roles != 0 {
				written.count(set, map[string]int{row.Setting: row.DefaultFor(set) + 1})
				written.count(set, map[string]int{row.Setting: row.FloorFor(set)})
			}
		}
		written.Roles[set.String()] = sizes
	}
	worker := roles.Set(roles.Worker)
	every := map[string]int{}
	for setting, size := range written.Roles[worker.String()].Defaults {
		every[setting] = size + 1
	}
	every[sharedSetting] = 16
	written.count(worker, every)
	written.count(worker, map[string]int{sharedSetting: 16})
	written.count(roles.All, map[string]int{sharedSetting: 52})
	return written
}

func TestTheDeploymentsPoolsAreWhatDispatchOpens(t *testing.T) {
	t.Parallel()
	want := dispatchsPools()
	file := filepath.Join(testcheckout.RepositoryRoot(t), poolsFile)
	if *update {
		encoded, err := json.MarshalIndent(want, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, append(encoded, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read the deployment's pools (-update writes them): %v", err)
	}
	var got pools
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s is not what Dispatch's pool table gives; go test ./internal/dispatch/store/deploymentpools -update writes it again, and infra/gcp's own table follows.\nThe file holds %+v\nDispatch gives %+v", poolsFile, got, want)
	}
}

func TestDispatchOpensTheDatabaseURLThatTheDeploymentWrites(t *testing.T) {
	t.Parallel()
	config, err := store.PoolConfig("postgres://example_user:example-password@127.0.0.1:5432/example_database?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join([]string{config.ConnConfig.User, config.ConnConfig.Password, config.ConnConfig.Host, config.ConnConfig.Database}, " ")
	if want := "example_user example-password 127.0.0.1 example_database"; got != want || config.ConnConfig.Port != 5432 || config.ConnConfig.TLSConfig != nil {
		t.Fatalf("Dispatch reads %s, port %d, TLS %t; want %s, port 5432, no TLS", got, config.ConnConfig.Port, config.ConnConfig.TLSConfig != nil, want)
	}
}
