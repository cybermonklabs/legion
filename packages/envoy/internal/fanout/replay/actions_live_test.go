//go:build natslive

package replay_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// row is one action of the model's step relation as a replay takes it on an arm: apply makes the
// arm take the action's operation, from the state before it to the state after it. A client
// action changes nothing of fan-out, and its row checks only that the arm's state stays as it was.
type row struct {
	apply func(r *replay, before, after modelState) error
}

// noArmEffect is the row of an action that changes nothing of fan-out: the comparison after it
// checks that the arm's state stayed what it was.
var noArmEffect = row{apply: func(*replay, modelState, modelState) error { return nil }}

// actions is the replay's row for every action of the model's step relation, by the name Quint
// records in an ITF trace's mbt::actionTaken. TestEveryModelActionHasAReplayRow holds it to the
// model's actions.
var actions = map[string]row{
	// The environment.
	"publish":       {apply: (*replay).publish},
	"registerN":     {apply: (*replay).registerN},
	"retireO":       {apply: (*replay).retireO},
	"absenceRetire": {apply: (*replay).absenceRetire},
	"takeover":      {apply: (*replay).takeover},
	"restartOwner":  {apply: (*replay).restartOwner},
	"tick":          {apply: (*replay).tick},
	"expire":        {apply: (*replay).expire},
	"restore":       {apply: (*replay).restore},
	"restoreFanout": {apply: (*replay).restoreFanout},
	// A restore of ENVOY_NOTIFICATIONS alone, which only notificationsRestore traces take.
	"restoreNotifications": {apply: (*replay).restoreNotifications},
	// Catch-up's witness on ENVOY_CONTROL, which changes nothing of fan-out.
	"catchupWitness": noArmEffect,
	// Fan-out's processes.
	"copyStep":            {apply: (*replay).copyStep},
	"commitStep":          {apply: (*replay).commitStep},
	"installCopyFence":    {apply: (*replay).installCopyFence},
	"installMailboxFence": {apply: (*replay).installMailboxFence},
	"activate":            {apply: (*replay).activate},
	"rebuildStep":         {apply: (*replay).rebuildStep},
	"rebuildCommit":       {apply: (*replay).rebuildCommit},
	"writerCopy":          {apply: (*replay).writerCopy},
	"writerPass":          {apply: (*replay).writerPass},
	// The clients. A heartbeat or a connection of a context whose record in force is a retirement
	// registers it again, which catch-up commits.
	"heartbeat":  {apply: (*replay).reregister},
	"connect":    {apply: (*replay).reregister},
	"readNext":   noArmEffect,
	"handleLive": noArmEffect,
	"loseFrame":  noArmEffect,
	"stall":      noArmEffect,
	"unstall":    noArmEffect,
	"goOff":      noArmEffect,
	"startN":     noArmEffect,
	// A trace module's step once its outcome is reached.
	"stutter": noArmEffect,
}

// TestEveryModelActionHasAReplayRow reads the model's actions from the pinned Quint's parse of its
// file, and fails for each action a step of any module of the model can take that has no row in
// actions, and for each row no such action has: a new action of the model fails it at the next run
// of formal-models (delivery-promise).
func TestEveryModelActionHasAReplayRow(t *testing.T) {
	stepActions := modelStepActions(t)
	var missing, stale []string
	for _, name := range stepActions {
		if _, ok := actions[name]; !ok {
			missing = append(missing, name)
		}
	}
	for name := range actions {
		if !slices.Contains(stepActions, name) {
			stale = append(stale, name)
		}
	}
	slices.Sort(stale)
	if len(missing) > 0 || len(stale) > 0 {
		t.Fatalf("the model's step relation takes the actions %q; no replay row takes %q, and the rows %q are no action of it", stepActions, missing, stale)
	}
}

// modelStepActions are the actions a step of the model takes, in ascending order: the leaves of
// the action definitions reachable from step in module deliveryPromise and in each trace module,
// a leaf being an action whose body applies no other action, as Quint names it in mbt::actionTaken.
func modelStepActions(t *testing.T) []string {
	t.Helper()
	modelreplay.Quint(t)
	quint, err := exec.LookPath("quint")
	if err != nil {
		t.Fatalf("model replay unavailable: %v", err)
	}
	root := repositoryRoot(t)
	irPath := filepath.Join(t.TempDir(), "ir.json")
	cmd := exec.CommandContext(t.Context(), quint, "parse", filepath.Join(root, model), "--out="+irPath)
	cmd.Dir = filepath.Dir(filepath.Join(root, model))
	if text, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("model replay unavailable: quint parse %s: %v\n%s", model, err, text)
	}
	data, err := os.ReadFile(irPath)
	if err != nil {
		t.Fatalf("model replay unavailable: %v", err)
	}
	var ir struct {
		Modules []struct {
			Name         string            `json:"name"`
			Declarations []json.RawMessage `json:"declarations"`
		} `json:"modules"`
	}
	if err := json.Unmarshal(data, &ir); err != nil {
		t.Fatalf("model replay unavailable: read Quint's parse of %s: %v", model, err)
	}
	type def struct{ refs []string }
	modules := map[string]map[string]def{}
	for _, m := range ir.Modules {
		defs := map[string]def{}
		for _, raw := range m.Declarations {
			var d struct {
				Kind      string `json:"kind"`
				Name      string `json:"name"`
				Qualifier string `json:"qualifier"`
				Expr      any    `json:"expr"`
			}
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatalf("model replay unavailable: read a declaration of module %s: %v", m.Name, err)
			}
			if d.Kind == "def" && d.Qualifier == "action" {
				defs[d.Name] = def{refs: references(d.Expr)}
			}
		}
		modules[m.Name] = defs
	}
	shared, ok := modules["promise"]
	if !ok {
		t.Fatalf("model replay unavailable: Quint's parse of %s holds no module promise", model)
	}
	leaves := map[string]bool{}
	for name, defs := range modules {
		if name == "promise" {
			continue
		}
		if _, ok := defs["step"]; !ok {
			continue
		}
		lookup := func(action string) (def, bool) {
			if d, ok := defs[action]; ok {
				return d, true
			}
			d, ok := shared[action]
			return d, ok
		}
		seen := map[string]bool{}
		var walk func(action string)
		walk = func(action string) {
			if seen[action] {
				return
			}
			seen[action] = true
			d, _ := lookup(action)
			leaf := true
			for _, ref := range d.refs {
				if _, ok := lookup(ref); ok && ref != action {
					leaf = false
					walk(ref)
				}
			}
			if leaf {
				leaves[action] = true
			}
		}
		walk("step")
	}
	if len(leaves) == 0 {
		t.Fatalf("model replay unavailable: no action is reachable from a step of %s", model)
	}
	var out []string
	for name := range leaves {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// references are the operator names an expression of Quint's parse applies or names.
func references(expr any) []string {
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if kind, _ := v["kind"].(string); kind == "app" {
				if op, ok := v["opcode"].(string); ok {
					out = append(out, op)
				}
			} else if kind == "name" {
				if name, ok := v["name"].(string); ok {
					out = append(out, name)
				}
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(expr)
	return out
}

// repositoryRoot is the repository above the test's directory: the one holding .github/ci-tools.yaml,
// as modelreplay finds it.
func repositoryRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".github", "ci-tools.yaml")); err == nil {
			return dir
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no repository above the test's directory holds .github/ci-tools.yaml")
		}
		dir = parent
	}
}
