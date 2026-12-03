package transform_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

const (
	anchorsID   = "20261201120000-anchors"
	modelDir    = "internal/model"
	anchorsDir  = "wire/anchors"
	anchorsFile = anchorsDir + "/anchor.go"
	modelPkg    = "example.com/m/internal/model"
	anchorsPkg  = "example.com/m/wire/anchors"
)

// anchorsMap moves the anchor family of package model, its test file included, into package
// anchors, with forwarders at model where aliases is set.
func anchorsMap(aliases bool) manifest.Manifest {
	return manifest.Manifest{
		ID: anchorsID, Kind: manifest.GoDeclExtract,
		Sources:       []string{modelDir, modelDir + "/anchor_test.go"},
		Destinations:  []string{anchorsFile, anchorsDir + "/anchor_test.go"},
		SourcePackage: modelPkg, DestPackage: anchorsPkg,
		Types:   []string{"Anchor", "AnchorInput", "Kind", "Box"},
		Funcs:   []string{"DecodeAnchor", "NewAnchors", "First", "Blank"},
		Consts:  []string{"KindQuote", "KindMark"},
		Aliases: aliases,
		Reads:   []string{modelDir},
		Writes:  []string{modelDir, anchorsDir, "api"},
	}
}

const modelGo = `package model

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Anchor identifies a document mark.
type Anchor struct {
	ArtifactID string ` + "`json:\"artifact_id\"`" + `
	Version    int    ` + "`json:\"version\"`" + `
}

// Kind is an anchor's kind.
type Kind int

// The kinds of anchor.
const (
	KindQuote Kind = iota
	KindMark
)

// AnchorInput selects document text.
type AnchorInput struct {
	Artifact string ` + "`json:\"artifact\"`" + `
}

// Box holds one value.
type Box[T any] struct{ V T }

// DecodeAnchor decodes a stored anchor.
func DecodeAnchor(data []byte, anchor *Anchor) error {
	if err := json.Unmarshal(data, anchor); err != nil {
		return errors.New("bad anchor")
	}
	return nil
}

// NewAnchors makes one anchor per id.
func NewAnchors(ids ...string) []Anchor {
	out := make([]Anchor, 0, len(ids))
	for _, id := range ids {
		out = append(out, Anchor{ArtifactID: id})
	}
	return out
}

// First is the first of xs.
func First[T any](xs []T) T { return xs[0] }

// Blank ignores its first argument.
func Blank(_ int, s string) string { return s }

// Unmoved stays in model.
type Unmoved struct{ ID string }

// Describe stays in model and uses a moved type.
func Describe(a Anchor) string { return fmt.Sprint(a.Version, a.Label()) }
`

// modelFiles is a module whose package model holds the anchor family, a production method on
// Anchor in a file of its own, the anchor tests the map moves, tests that stay, and callers of
// model in another package and in model's external test package.
func modelFiles() map[string]string {
	return map[string]string{
		"go.mod":                        "module example.com/m\n\ngo 1.27\n",
		modelDir + "/model.go":          modelGo,
		modelDir + "/anchor_methods.go": "package model\n\nimport \"strings\"\n\n// Label is the anchor's label.\nfunc (a Anchor) Label() string { return strings.ToUpper(a.ArtifactID) }\n",
		modelDir + "/anchor_test.go":    "package model\n\nimport \"testing\"\n\nfunc TestDecodeAnchor(t *testing.T) {\n\tvar a Anchor\n\tif err := DecodeAnchor([]byte(`{\"version\": 3}`), &a); err != nil || a.Version != 3 {\n\t\tt.Fatalf(\"DecodeAnchor = %v, %v\", a, err)\n\t}\n}\n",
		modelDir + "/other_test.go":     "package model\n\nimport \"testing\"\n\nfunc TestDescribe(t *testing.T) {\n\t_ = Describe(Anchor{Version: 2})\n\t_ = Unmoved{}\n}\n",
		modelDir + "/external_test.go":  "package model_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/internal/model\"\n)\n\nfunc TestExternal(t *testing.T) {\n\t_ = model.Anchor{}\n\t_ = model.Unmoved{}\n}\n",
		"api/api.go": `package api

import "example.com/m/internal/model"

// First is the first anchor.
var First = model.First(model.NewAnchors("a", "b"))

// Mark is the mark kind.
var Mark = model.KindMark

// Decode decodes one anchor.
func Decode(data []byte) (model.Anchor, error) {
	var a model.Anchor
	err := model.DecodeAnchor(data, &a)
	return a, err
}

// Boxed boxes an anchor input.
var Boxed = model.Box[model.AnchorInput]{}

// Kept is a model declaration the move leaves.
var Kept = model.Unmoved{}
`,
	}
}

// lacks fails the test where content holds any of unwanted.
func lacks(t *testing.T, name, content string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(content, u) {
			t.Fatalf("%s still has %q:\n%s", name, u, content)
		}
	}
}

// sameBlobs fails the test where any of paths is not the same object in a and b.
func sameBlobs(t *testing.T, dir, a, b string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if testrepo.Git(t, dir, "rev-parse", a+":"+p) != testrepo.Git(t, dir, "rev-parse", b+":"+p) {
			t.Fatalf("%s changed, and the move does not touch it:\n%s", p, testrepo.Show(t, dir, b, p))
		}
	}
}

// refusedAs fails the test unless err is a refusal of kind whose subject starts with subject,
// with a Next line.
func refusedAs(t *testing.T, err error, kind, subject string) *refuse.Refusal {
	t.Helper()
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != kind || !strings.HasPrefix(refusal.Subject, subject) || refusal.Next == "" {
		t.Fatalf("Apply = %v, want a %s refusal naming %s with a Next line", err, kind, subject)
	}
	return refusal
}

// The go_decl_extract transform moves the map's declarations and the production methods on its
// types into the destination package, with the map's test file; leaves //go:fix inline forwarders
// where the map asks, or else rewrites every reference to the destination; leaves every other file
// byte for byte; gives a tree that builds and vets; and changes nothing applied a second time.
func TestGoExtractTransform(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()

	t.Run("moves the declarations and their methods and leaves forwarders", func(t *testing.T) {
		r, dir, tree := repo(t, modelFiles())
		got, err := transform.Apply(ctx, r, tree, anchorsMap(true))
		if err != nil {
			t.Fatal(err)
		}
		paths := testrepo.Paths(t, dir, got)
		for _, gone := range []string{modelDir + "/anchor_methods.go", modelDir + "/anchor_test.go"} {
			if slices.Contains(paths, gone) {
				t.Fatalf("%s is left in model; tree holds %v", gone, paths)
			}
		}
		anchors := testrepo.Show(t, dir, got, anchorsFile) + "\n"
		gofmtClean(t, anchorsFile, anchors)
		testrepo.Contains(t, anchorsFile, anchors, "package anchors\n", `"encoding/json"`, `"errors"`, `"strings"`,
			"// Anchor identifies a document mark.\ntype Anchor struct {", "type Kind int", "KindQuote Kind = iota",
			"type AnchorInput struct", "type Box[T any] struct{ V T }",
			"// DecodeAnchor decodes a stored anchor.\nfunc DecodeAnchor(data []byte, anchor *Anchor) error {\n\tif err := json.Unmarshal(data, anchor); err != nil {",
			"func NewAnchors(ids ...string) []Anchor {", "func First[T any](xs []T) T { return xs[0] }",
			"func Blank(_ int, s string) string { return s }",
			"// Label is the anchor's label.\nfunc (a Anchor) Label() string { return strings.ToUpper(a.ArtifactID) }")
		lacks(t, anchorsFile, anchors, "Unmoved", "Describe", `"fmt"`)

		model := testrepo.Show(t, dir, got, modelDir+"/model.go") + "\n"
		gofmtClean(t, modelDir+"/model.go", model)
		testrepo.Contains(t, modelDir+"/model.go", model, `"example.com/m/wire/anchors"`, `"fmt"`,
			"//go:fix inline\ntype Anchor = anchors.Anchor\n", "//go:fix inline\ntype Kind = anchors.Kind\n",
			"//go:fix inline\ntype Box[T any] = anchors.Box[T]\n",
			"//go:fix inline\nconst KindQuote = anchors.KindQuote\n", "//go:fix inline\nconst KindMark = anchors.KindMark\n",
			"func DecodeAnchor(data []byte, anchor *Anchor) error {\n\treturn anchors.DecodeAnchor(data, anchor)\n}\n",
			"func NewAnchors(ids ...string) []Anchor {\n\treturn anchors.NewAnchors(ids...)\n}\n",
			"func First[T any](xs []T) T {\n\treturn anchors.First[T](xs)\n}\n",
			"// Unmoved stays in model.\ntype Unmoved struct{ ID string }",
			"func Describe(a Anchor) string { return fmt.Sprint(a.Version, a.Label()) }")
		lacks(t, modelDir+"/model.go", model, `"encoding/json"`, `"errors"`, "type Anchor struct", "json.Unmarshal", "Deprecated")
		if !strings.Contains(model, "func Blank(") || !strings.Contains(model, "return anchors.Blank(") {
			t.Fatalf("model.go has no forwarder of Blank:\n%s", model)
		}

		movedTest := testrepo.Show(t, dir, got, anchorsDir+"/anchor_test.go")
		if want := strings.Replace(modelFiles()[modelDir+"/anchor_test.go"], "package model\n", "package anchors\n", 1); movedTest+"\n" != want {
			t.Fatalf("%s/anchor_test.go =\n%s\nwant\n%s", anchorsDir, movedTest, want)
		}
		sameBlobs(t, dir, tree, got, "go.mod", modelDir+"/other_test.go", modelDir+"/external_test.go", "api/api.go")
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))

		again, err := transform.Apply(ctx, r, got, anchorsMap(true))
		if err != nil || again != got {
			t.Fatalf("a second application changed the tree: %s, %v; want %s", again, err, got)
		}
	})

	t.Run("moves an entire const block without changing iota values", func(t *testing.T) {
		files := modelFiles()
		files[modelDir+"/model.go"] = strings.Replace(modelGo, "KindQuote Kind = iota\n\tKindMark", "_ Kind = iota\n\tKindQuote\n\tKindMark", 1)
		files["api/kinds.go"] = `package api

import "example.com/m/internal/model"

var _ [model.KindQuote - 1]struct{}
var _ [1 - model.KindQuote]struct{}
var _ [model.KindMark - 2]struct{}
var _ [2 - model.KindMark]struct{}
`
		r, dir, tree := repo(t, files)
		got, err := transform.Apply(ctx, r, tree, anchorsMap(true))
		if err != nil {
			t.Fatal(err)
		}
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))
	})

	t.Run("without aliases every reference moves to the destination", func(t *testing.T) {
		r, dir, tree := repo(t, modelFiles())
		got, err := transform.Apply(ctx, r, tree, anchorsMap(false))
		if err != nil {
			t.Fatal(err)
		}
		model := testrepo.Show(t, dir, got, modelDir+"/model.go") + "\n"
		gofmtClean(t, modelDir+"/model.go", model)
		testrepo.Contains(t, modelDir+"/model.go", model, `"example.com/m/wire/anchors"`, "func Describe(a anchors.Anchor) string", "type Unmoved struct")
		lacks(t, modelDir+"/model.go", model, "go:fix", "type Anchor", "func DecodeAnchor", "KindMark")
		other := testrepo.Show(t, dir, got, modelDir+"/other_test.go") + "\n"
		gofmtClean(t, modelDir+"/other_test.go", other)
		testrepo.Contains(t, modelDir+"/other_test.go", other, `"example.com/m/wire/anchors"`, "Describe(anchors.Anchor{Version: 2})", "_ = Unmoved{}")
		external := testrepo.Show(t, dir, got, modelDir+"/external_test.go") + "\n"
		gofmtClean(t, modelDir+"/external_test.go", external)
		testrepo.Contains(t, modelDir+"/external_test.go", external, `"example.com/m/internal/model"`, `"example.com/m/wire/anchors"`, "_ = anchors.Anchor{}", "_ = model.Unmoved{}")
		api := testrepo.Show(t, dir, got, "api/api.go") + "\n"
		gofmtClean(t, "api/api.go", api)
		testrepo.Contains(t, "api/api.go", api, `"example.com/m/internal/model"`, `"example.com/m/wire/anchors"`,
			`anchors.First(anchors.NewAnchors("a", "b"))`, "var Mark = anchors.KindMark", "func Decode(data []byte) (anchors.Anchor, error)",
			"err := anchors.DecodeAnchor(data, &a)", "anchors.Box[anchors.AnchorInput]{}", "var Kept = model.Unmoved{}")
		sameBlobs(t, dir, tree, got, "go.mod")
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))

		again, err := transform.Apply(ctx, r, got, anchorsMap(false))
		if err != nil || again != got {
			t.Fatalf("a second application changed the tree: %s, %v; want %s", again, err, got)
		}
	})

	t.Run("a moved external test calls a test method through an imported function", func(t *testing.T) {
		const external = "external_test.go"
		for _, row := range []struct {
			name, file, receiver string
			aliases, carries     bool
		}{
			{"method moves with alias", "anchor_test.go", "Anchor", true, true},
			{"method moves with rewritten import", "anchor_test.go", "Anchor", false, true},
			{"method stays", "export_test.go", "Unmoved", true, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				files := modelFiles()
				method := "\nfunc (a " + row.receiver + ") TestLabel() string { return \"anchor\" }\n"
				file := modelDir + "/" + row.file
				if files[file] == "" {
					files[file] = "package model\n"
				}
				files[file] += method
				files[modelDir+"/"+external] = fmt.Sprintf(`package model_test

import (
	"slices"
	"testing"
	"example.com/m/internal/model"
)

func TestExternal(t *testing.T) { _ = slices.Clone([]model.%s{{}})[0].TestLabel() }
`, row.receiver)
				m := anchorsMap(row.aliases)
				m.Sources = append(m.Sources, modelDir+"/"+external)
				m.Destinations = append(m.Destinations, anchorsDir+"/"+external)
				r, dir, tree := repo(t, files)
				got, err := transform.Apply(ctx, r, tree, m)
				if !row.carries {
					refusedAs(t, err, "moved-test-dependency", modelDir+"/"+external+":9")
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				work := testrepo.CheckoutTree(t, dir, got)
				if out, err := testrepo.Try(work, "go", "test", "./..."); err != nil {
					t.Fatalf("go test failed after the carry: %v\n%s", err, out)
				}
			})
		}
	})

	t.Run("a tree without the declarations is left as it is", func(t *testing.T) {
		r, _, tree := repo(t, map[string]string{
			"go.mod":               "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go": "package model\n\n// Unmoved stays in model.\ntype Unmoved struct{ ID string }\n",
		})
		got, err := transform.Apply(ctx, r, tree, anchorsMap(true))
		if err != nil || got != tree {
			t.Fatalf("Apply = %s, %v; want the tree %s unchanged", got, err, tree)
		}
	})

	t.Run("an occupied destination is refused", func(t *testing.T) {
		files := modelFiles()
		files[anchorsFile] = "package anchors\n\n// ExistingDestination is the branch's own declaration.\nconst ExistingDestination = 1\n"
		r, _, tree := repo(t, files)
		_, err := transform.Apply(ctx, r, tree, anchorsMap(true))
		refusedAs(t, err, "occupied-destination", anchorsFile)
	})

	t.Run("a destination package that declares a moved name is refused", func(t *testing.T) {
		files := modelFiles()
		files[anchorsDir+"/other.go"] = "package anchors\n\n// Anchor is another anchor.\ntype Anchor struct{}\n"
		r, _, tree := repo(t, files)
		_, err := transform.Apply(ctx, r, tree, anchorsMap(true))
		refusal := refusedAs(t, err, "occupied-destination", anchorsDir+"/other.go:4")
		if !strings.Contains(refusal.Reason, "Anchor") {
			t.Fatalf("the refusal does not name Anchor: %v", refusal)
		}
	})

	t.Run("a moved declaration in a build-constrained file is refused", func(t *testing.T) {
		for name, file := range map[string]string{
			"blank_tagged.go":    "//go:build linux\n\npackage model\n\n// Blank ignores its first argument.\nfunc Blank(_ int, s string) string { return s }\n",
			"blank_linux.gen.go": "package model\n\n// Blank ignores its first argument.\nfunc Blank(_ int, s string) string { return s }\n",
		} {
			t.Run(name, func(t *testing.T) {
				files := modelFiles()
				files[modelDir+"/model.go"] = strings.Replace(modelGo, "// Blank ignores its first argument.\nfunc Blank(_ int, s string) string { return s }\n", "", 1)
				files[modelDir+"/"+name] = file
				r, _, tree := repo(t, files)
				_, err := transform.Apply(ctx, r, tree, anchorsMap(true))
				refusedAs(t, err, "build-constrained", modelDir+"/"+name+":")
			})
		}
	})

	t.Run("a forwarder reaches the destination past a parameter of the package's name", func(t *testing.T) {
		r, dir, tree := repo(t, modelFiles())
		m := anchorsMap(true)
		m.DestPackage = "example.com/m/wire/anchor"
		m.Destinations = []string{"wire/anchor/anchor.go", "wire/anchor/anchor_test.go"}
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil {
			t.Fatal(err)
		}
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))
	})

	t.Run("an exported moved func whose signature names an unexported moved type is refused", func(t *testing.T) {
		model := "package model\n\n// Anchor identifies a mark.\ntype Anchor struct{ Quote string }\n\ntype option func(*Anchor)\n\n// WithQuote sets the quote.\nfunc WithQuote(q string) option { return func(a *Anchor) { a.Quote = q } }\n"
		r, _, tree := repo(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", modelDir + "/model.go": model})
		m := manifest.Manifest{ID: anchorsID, Kind: manifest.GoDeclExtract, Sources: []string{modelDir}, Destinations: []string{anchorsFile},
			SourcePackage: modelPkg, DestPackage: anchorsPkg, Types: []string{"Anchor", "option"}, Funcs: []string{"WithQuote"}, Aliases: true, Writes: []string{modelDir, anchorsDir}}
		_, err := transform.Apply(ctx, r, tree, m)
		refusal := refusedAs(t, err, "private-method", modelDir+"/model.go:9")
		if !strings.Contains(refusal.Reason, "WithQuote") || !strings.Contains(refusal.Reason, "option") {
			t.Fatalf("the refusal does not name WithQuote's use of option: %v", refusal)
		}
	})

	t.Run("a file whose only import block is empty takes the destination import", func(t *testing.T) {
		model := "package model\n\nimport ()\n\n// Anchor is a mark.\ntype Anchor struct{ ID string }\n\n// Other stays.\ntype Other struct{ A Anchor }\n"
		r, dir, tree := repo(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", modelDir + "/model.go": model})
		m := manifest.Manifest{ID: anchorsID, Kind: manifest.GoDeclExtract, Sources: []string{modelDir}, Destinations: []string{anchorsFile},
			SourcePackage: modelPkg, DestPackage: anchorsPkg, Types: []string{"Anchor"}, Aliases: true, Writes: []string{modelDir, anchorsDir}}
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil {
			t.Fatal(err)
		}
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))
	})

	t.Run("a package's name is read from a file go build reads", func(t *testing.T) {
		files := modelFiles()
		files["internal/text/a_gen.go"] = "//go:build ignore\n\npackage main\n\nfunc main() {}\n"
		files["internal/text/text.go"] = "package text\n\n// Upper is s, upper.\nfunc Upper(s string) string { return s }\n"
		files[modelDir+"/model.go"] = strings.Replace(modelGo, "\t\"fmt\"\n", "\t\"fmt\"\n\n\t\"example.com/m/internal/text\"\n", 1) + "\n// Shout stays in model.\nfunc Shout(s string) string { return text.Upper(s) }\n"
		r, dir, tree := repo(t, files)
		got, err := transform.Apply(ctx, r, tree, anchorsMap(true))
		if err != nil {
			t.Fatal(err)
		}
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))
	})

	t.Run("an init function a moved test file and the destination both declare is no collision", func(t *testing.T) {
		files := modelFiles()
		files[modelDir+"/anchor_test.go"] += "\nfunc init() {}\n"
		files[anchorsDir+"/setup_test.go"] = "package anchors\n\nfunc init() {}\n"
		files[anchorsDir+"/doc.go"] = "// Package anchors holds document anchors.\npackage anchors\n"
		r, dir, tree := repo(t, files)
		got, err := transform.Apply(ctx, r, tree, anchorsMap(true))
		if err != nil {
			t.Fatal(err)
		}
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))
	})

	t.Run("a map whose source_package is not the tree's is refused", func(t *testing.T) {
		r, _, tree := repo(t, modelFiles())
		m := anchorsMap(true)
		m.SourcePackage = "example.com/m/internal/elsewhere"
		_, err := transform.Apply(ctx, r, tree, m)
		refusedAs(t, err, "invalid-map", anchorsID)
	})

	t.Run("a map whose first destination is no Go file is refused", func(t *testing.T) {
		r, _, tree := repo(t, modelFiles())
		m := anchorsMap(true)
		m.Destinations = []string{anchorsDir, anchorsDir + "/anchor_test.go"}
		_, err := transform.Apply(ctx, r, tree, m)
		refusedAs(t, err, "invalid-map", anchorsID)
	})
}
