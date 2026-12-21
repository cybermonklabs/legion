package manifest

import "testing"

func familyInput() fields {
	return fields{"family": "approved", "path": "shards/approved_{shard}.qnt", "shards": 16, "depth": "deep", "use": "tlc-main", "timeout": "75m"}
}

func TestFamilyRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, field, why string
		value            any
	}{
		{"zero", "shards", "expected a positive integer", 0},
		{"negative", "shards", "expected a positive integer", -1},
		{"not integer", "shards", "expected a positive integer", 1.5},
		{"not deep", "depth", "a family needs deep", "ci"},
		{"no placeholder", "path", "exactly one {shard}", "shards/approved.qnt"},
		{"two placeholders", "path", "exactly one {shard}", "{shard}/approved_{shard}.qnt"},
		{"outside tree", "path", "expected a relative path", "../{shard}.qnt"},
		{"numeric timeout", "timeout", "expected a positive Go duration", 15},
		{"zero duration", "timeout", "expected a positive Go duration", "0s"},
		{"negative duration", "timeout", "expected a positive Go duration", "-1s"},
		{"wrong use", "use", "expected tlc-main", "quint-test"},
		{"generator is a shell line", "generate", "expected an array", "bun generator.ts {shard}"},
		{"empty argv", "generate", "expected a non-empty array", []any{}},
		{"non-string arg", "generate[1]", "expected a string", []any{"bun", 1, "{shard}"}},
		{"generator has no placeholder", "generate", "expected exactly one {shard}", []any{"bun", "generator.ts"}},
		{"placeholder only in program", "generate[0]", "not allowed in the generator program", []any{"gen_{shard}.sh", "literal"}},
		{"placeholder in program and argument", "generate[0]", "not allowed in the generator program", []any{"gen_{shard}.sh", "{shard}"}},
		{"generator has two placeholders", "generate", "expected exactly one {shard}", []any{"bun", "{shard}", "{shard}"}},
		{"missing program", "generate[0]", "expected a regular repository file or a pinned tool", []any{"not-pinned", "{shard}"}},
		{"unmatched pin", "generate[0]", "expected a regular repository file or a pinned tool", []any{"quint", "{shard}"}},
		{"directory program", "generate[0]", "expected a regular repository file or a pinned tool", []any{fixtureDir, "{shard}"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.write("gen_{shard}.sh", "fake generator")
			in := familyInput()
			field := tc.field
			if field == "generate[0]" || field == "generate[1]" {
				field = "generate"
			}
			in[field] = tc.value
			f.model["inputs"] = []fields{in}
			f.refused("inputs[0]."+tc.field, tc.why)
		})
	}
	t.Run("duplicate", func(t *testing.T) {
		f := newFixture(t)
		f.model["inputs"] = []fields{familyInput(), familyInput()}
		f.refused("inputs[1].family", "duplicate name")
	})
	t.Run("Lean", func(t *testing.T) {
		f := newFixture(t)
		f.addLean()["inputs"] = []fields{familyInput()}
		f.refused("inputs[0].use", "tlc-main needs a Quint model", "models[1] (lean)")
	})
}

func TestFamilyAcceptsMissingShardAndOnlyChecksGeneratorProgram(t *testing.T) {
	f := newFixture(t)
	in := familyInput()
	f.model["inputs"] = []fields{in}
	f.valid(1) // The shard can be committed or generated, but need not exist at validation.
	f.write("generators/fake", "fake generator")
	f.write(".bun-version", "1.4.4\n")
	f.write("tools/go.mod", "module example.com/tools\n\ngo 1.27.3\n")
	f.write(ToolRows, "tools:\n  - name: quint\n    version: 0.35.0\n")
	for _, p := range []string{"generators/fake", "bun", "go", "quint"} {
		in["generate"] = []string{p, "script-does-not-exist", "{shard}"}
		m := f.load().Models()[0].Inputs[0]
		if m.Shards != 16 || m.Family != "approved" || m.Generate[0] != p {
			t.Fatal(m)
		}
	}
}

// The families run one after another, once the exhaustive checks have ended.
func TestFitCountsEachFamilyOnce(t *testing.T) {
	f := newFixture(t)
	one, two := familyInput(), familyInput()
	two["family"] = "rejected"
	one["timeout"], two["timeout"] = "120m", "120m"
	f.model["inputs"] = []fields{one, two}
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "witness": "1m", "fault": "1m", "transpile": "1s"}
	f.valid(1)
	two["timeout"] = "150m"
	f.refused("depths.deep", "at --jobs 4, the time term")
}
