package delivery

import (
	"os"
	"os/exec"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore/lockrecords"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCheckedDeploysTakeAllProgramSetsBeforePrograms(t *testing.T) {
	const child = "DISPATCH_TEST_CHECKED_DEPLOYS_ORDER"
	if os.Getenv(child) == "" {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(t.Context(), executable, "-test.run=^TestCheckedDeploysTakeAllProgramSetsBeforePrograms$", "-test.v")
		command.Env = append(os.Environ(), child+"=1", advisorystore.RecordEnv+"="+t.TempDir())
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("record checked-deploy lock order: %v\n%s", err, output)
		}
		return
	}

	database := storetest.Open(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := LockCheckedDeploys(t.Context(), tx, map[string][]string{
		"example/a": {"renderer"},
		"example/b": nil,
	}); err != nil {
		t.Fatal(err)
	}
	records, _, err := lockrecords.Read[advisorystore.Record](os.Getenv(advisorystore.RecordEnv))
	if err != nil {
		t.Fatal(err)
	}
	var deploys []advisorystore.Record
	for _, record := range records {
		for _, take := range record.Takes {
			if take.Class == "deploy-program-set" || take.Class == "deploy-program" {
				deploys = append(deploys, record)
				break
			}
		}
	}
	graph := advisorystore.NewGraph(deploys)
	if len(deploys) != 2 || len(graph[advisorystore.Edge{From: "deploy-program-set", To: "deploy-program"}]) == 0 {
		t.Fatalf("checked deploys recorded %d takes and graph %v, want program-set before program", len(deploys), graph)
	}
	if inversions := graph.Inversions(advisorystore.Order, nil); len(inversions) != 0 {
		t.Fatalf("checked deploy lock order: %v", inversions)
	}
}

func TestCheckedDeploysLeaveTheCallersProgramListsAsGiven(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	programs := []string{"renderer", "api", "api"}
	given := slices.Clone(programs)
	if err := LockCheckedDeploys(t.Context(), tx, map[string][]string{"example/a": programs}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(programs, given) {
		t.Fatalf("LockCheckedDeploys left the caller's programs %q, want %q as given", programs, given)
	}
}
