package transform_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
	"github.com/cybermonklabs/legion/tools/moves/internal/transform"
)

const (
	anchorsID   = "20261201120000-anchors"
	modelDir    = "internal/model"
	anchorsDir  = "wire/anchors"
	anchorsFile = anchorsDir + "/anchor.go"
	modelPkg    = "example.com/m/internal/model"
	anchorsPkg  = "example.com/m/wire/anchors"
)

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

func extractMap(types, funcs []string, aliases bool) manifest.Manifest {
	return manifest.Manifest{
		ID: anchorsID, Kind: manifest.GoDeclExtract,
		Sources:       []string{modelDir},
		Destinations:  []string{anchorsFile},
		SourcePackage: modelPkg, DestPackage: anchorsPkg,
		Types: types, Funcs: funcs, Aliases: aliases,
		Reads: []string{modelDir}, Writes: []string{modelDir, anchorsDir},
	}
}

func lineOf(t testing.TB, content, needle string) int {
	t.Helper()
	i := strings.Index(content, needle)
	if i < 0 {
		t.Fatalf("no line holds %q:\n%s", needle, content)
	}
	return strings.Count(content[:i], "\n") + 1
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

func lacks(t *testing.T, name, content string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(content, u) {
			t.Fatalf("%s still has %q:\n%s", name, u, content)
		}
	}
}

func sameBlobs(t *testing.T, dir, a, b string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if testrepo.Git(t, dir, "rev-parse", a+":"+p) != testrepo.Git(t, dir, "rev-parse", b+":"+p) {
			t.Fatalf("%s changed, and the move does not touch it:\n%s", p, testrepo.Show(t, dir, b, p))
		}
	}
}

func refusedAs(t *testing.T, err error, kind, subject string) *refuse.Refusal {
	t.Helper()
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != kind || !strings.HasPrefix(refusal.Subject, subject) || refusal.Next == "" {
		t.Fatalf("Apply = %v, want a %s refusal naming %s with a Next line", err, kind, subject)
	}
	return refusal
}

func TestGoExtractTransform(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())

	t.Run("moves the declarations and their methods and leaves forwarders", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
		files := modelFiles()
		files["internal/wait/wait.go"] = `// Package wait waits for values on channels.
package wait

// Sent is the value a channel delivered.
type Sent struct{ Frame any }

// Receive waits for the next value of ch.
func Receive[T any](ch <-chan T) Sent { return Sent{Frame: <-ch} }

// Queue holds values in arrival order.
type Queue[T any] struct{ Items []T }
`
		files[modelDir+"/model.go"] = strings.Replace(modelGo, "\t\"fmt\"\n", "\t\"fmt\"\n\n\t\"example.com/m/internal/wait\"\n", 1) + `
// Pending queues anchors.
var Pending wait.Queue[Anchor]

// NextAnchor is the anchor ch delivers next, if it is one.
func NextAnchor(ch <-chan any) (Anchor, bool) {
	sent := wait.Receive(ch)
	anchor, ok := sent.Frame.(Anchor)
	return anchor, ok
}

// NextKind is the kind ch delivers next.
func NextKind(ch <-chan any) Kind { return wait.Receive(ch).Frame.(Kind) }

// NextInput is the anchor input ch delivers next.
func NextInput(ch <-chan any) *AnchorInput { return wait.Receive(ch).Frame.(*AnchorInput) }

// KindName names the kind of value ch delivers next.
func KindName(ch <-chan any) string {
	switch wait.Receive(ch).Frame.(type) {
	case Kind:
		return "kind"
	}
	return "other"
}

// OwnKind reports whether ch delivers a value of its own Kind type next.
func OwnKind(ch <-chan any) bool {
	type Kind string
	_, own := wait.Receive(ch).Frame.(Kind)
	return own
}
`
		files[modelDir+"/other_test.go"] = `package model

import (
	"testing"

	"example.com/m/internal/wait"
)

func TestDescribe(t *testing.T) {
	_ = Describe(Anchor{Version: 2})
	_ = Unmoved{}
}

type liveConn struct{ frames chan any }

func (c *liveConn) anchorSent(t *testing.T) Anchor {
	t.Helper()
	sent := wait.Receive(c.frames)
	anchor, ok := sent.Frame.(Anchor)
	if !ok {
		t.Fatalf("sent %T, want an anchor", sent.Frame)
	}
	return anchor
}

func (c *liveConn) anchorsSent() []Anchor { return wait.Receive(c.frames).Frame.([]Anchor) }

func ownAnchor[Anchor any](c *liveConn) bool {
	_, own := wait.Receive(c.frames).Frame.(Anchor)
	return own
}

func TestReceived(t *testing.T) {
	c := &liveConn{frames: make(chan any, 4)}
	c.frames <- Anchor{Version: 1}
	c.frames <- []Anchor{{Version: 2}}
	c.frames <- KindMark
	c.frames <- 3
	if got := c.anchorSent(t); got.Version != 1 {
		t.Fatalf("anchorSent = %v, want version 1", got)
	}
	if got := c.anchorsSent(); len(got) != 1 || got[0].Version != 2 {
		t.Fatalf("anchorsSent = %v, want one anchor of version 2", got)
	}
	switch sent := wait.Receive(c.frames).Frame.(type) {
	case Kind:
		queued := wait.Queue[Kind]{Items: []Kind{sent}}
		if queued.Items[0] != KindMark {
			t.Fatalf("queued %v, want KindMark", queued.Items)
		}
	default:
		t.Fatalf("sent %T, want a kind", sent)
	}
	if !ownAnchor[int](c) {
		t.Fatal("ownAnchor[int] = false for an int")
	}
}
`
		r, dir, tree := repo(t, files)
		got, err := transform.Apply(ctx, r, tree, anchorsMap(false))
		if err != nil {
			t.Fatal(err)
		}
		model := testrepo.Show(t, dir, got, modelDir+"/model.go") + "\n"
		gofmtClean(t, modelDir+"/model.go", model)
		testrepo.Contains(t, modelDir+"/model.go", model, `"example.com/m/wire/anchors"`, "func Describe(a anchors.Anchor) string", "type Unmoved struct",
			"var Pending wait.Queue[anchors.Anchor]\n", "anchor, ok := sent.Frame.(anchors.Anchor)\n",
			"wait.Receive(ch).Frame.(anchors.Kind)", "wait.Receive(ch).Frame.(*anchors.AnchorInput)",
			"\tcase anchors.Kind:\n", "\ttype Kind string\n\t_, own := wait.Receive(ch).Frame.(Kind)\n")
		lacks(t, modelDir+"/model.go", model, "go:fix", "type Anchor", "func DecodeAnchor", "KindMark")
		other := testrepo.Show(t, dir, got, modelDir+"/other_test.go") + "\n"
		gofmtClean(t, modelDir+"/other_test.go", other)
		testrepo.Contains(t, modelDir+"/other_test.go", other, `"example.com/m/wire/anchors"`, "Describe(anchors.Anchor{Version: 2})", "_ = Unmoved{}",
			"anchor, ok := sent.Frame.(anchors.Anchor)\n",
			"wait.Receive(c.frames).Frame.([]anchors.Anchor)",
			"func ownAnchor[Anchor any](c *liveConn) bool {\n\t_, own := wait.Receive(c.frames).Frame.(Anchor)\n",
			"\tcase anchors.Kind:\n\t\tqueued := wait.Queue[anchors.Kind]{Items: []anchors.Kind{sent}}\n")
		external := testrepo.Show(t, dir, got, modelDir+"/external_test.go") + "\n"
		gofmtClean(t, modelDir+"/external_test.go", external)
		testrepo.Contains(t, modelDir+"/external_test.go", external, `"example.com/m/internal/model"`, `"example.com/m/wire/anchors"`, "_ = anchors.Anchor{}", "_ = model.Unmoved{}")
		api := testrepo.Show(t, dir, got, "api/api.go") + "\n"
		gofmtClean(t, "api/api.go", api)
		testrepo.Contains(t, "api/api.go", api, `"example.com/m/internal/model"`, `"example.com/m/wire/anchors"`,
			`anchors.First(anchors.NewAnchors("a", "b"))`, "var Mark = anchors.KindMark", "func Decode(data []byte) (anchors.Anchor, error)",
			"err := anchors.DecodeAnchor(data, &a)", "anchors.Box[anchors.AnchorInput]{}", "var Kept = model.Unmoved{}")
		sameBlobs(t, dir, tree, got, "go.mod", "internal/wait/wait.go")
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))

		again, err := transform.Apply(ctx, r, got, anchorsMap(false))
		if err != nil || again != got {
			t.Fatalf("a second application changed the tree: %s, %v; want %s", again, err, got)
		}
	})

	t.Run("a moved external test calls a test method through an imported function", func(t *testing.T) {
		t.Parallel()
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
				t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
		files := modelFiles()
		files[anchorsFile] = "package anchors\n\n// ExistingDestination is the branch's own declaration.\nconst ExistingDestination = 1\n"
		r, _, tree := repo(t, files)
		_, err := transform.Apply(ctx, r, tree, anchorsMap(true))
		refusedAs(t, err, "occupied-destination", anchorsFile)
	})

	t.Run("a destination package that declares a moved name is refused", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
		for name, file := range map[string]string{
			"blank_tagged.go":    "//go:build linux\n\npackage model\n\n// Blank ignores its first argument.\nfunc Blank(_ int, s string) string { return s }\n",
			"blank_linux.gen.go": "package model\n\n// Blank ignores its first argument.\nfunc Blank(_ int, s string) string { return s }\n",
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
		r, _, tree := repo(t, modelFiles())
		m := anchorsMap(true)
		m.SourcePackage = "example.com/m/internal/elsewhere"
		_, err := transform.Apply(ctx, r, tree, m)
		refusedAs(t, err, "invalid-map", anchorsID)
	})

	t.Run("a map whose first destination is no Go file is refused", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, modelFiles())
		m := anchorsMap(true)
		m.Destinations = []string{anchorsDir, anchorsDir + "/anchor_test.go"}
		_, err := transform.Apply(ctx, r, tree, m)
		refusedAs(t, err, "invalid-map", anchorsID)
	})
}

func TestGoExtractAnalysisRegressions(t *testing.T) {
	ctx := testrepo.Context(context.Background())

	t.Run("a staying implementer cannot satisfy a moved interface", func(t *testing.T) {
		t.Parallel()
		source := `package model

type Event interface{ isEvent() }
type Created struct{}
func (Created) isEvent() {}
type Deleted struct{}
func (Deleted) isEvent() {}
func All() []Event { return []Event{Created{}, Deleted{}} }
`
		r, _, tree := repo(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", modelDir + "/model.go": source})
		_, err := transform.Apply(ctx, r, tree, extractMap([]string{"Event", "Created"}, nil, true))
		refusal := refusedAs(t, err, "private-method", fmt.Sprintf("%s/model.go:%d", modelDir, lineOf(t, source, "func (Deleted) isEvent")))
		testrepo.Contains(t, "the refusal", refusal.Reason, "Deleted.isEvent", "Event")
	})

	t.Run("a staying method cannot match an interface literal in a moved function", func(t *testing.T) {
		t.Parallel()
		source := `package model

func Name(v any) string {
	if n, ok := v.(interface{ name() string }); ok {
		return n.name()
	}
	return ""
}
type Unmoved struct{}
func (Unmoved) name() string { return "unmoved" }
`
		r, _, tree := repo(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", modelDir + "/model.go": source})
		_, err := transform.Apply(ctx, r, tree, extractMap(nil, []string{"Name"}, true))
		refusal := refusedAs(t, err, "private-method", fmt.Sprintf("%s/model.go:%d", modelDir, lineOf(t, source, "func (Unmoved) name")))
		testrepo.Contains(t, "the refusal", refusal.Reason, "Unmoved.name", "Name")
	})

	t.Run("a moved type cannot keep satisfying a staying private interface", func(t *testing.T) {
		t.Parallel()
		source := `package model

type Event interface{ isEvent() }
type Created struct{}
func (Created) isEvent() {}
`
		r, _, tree := repo(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", modelDir + "/model.go": source})
		_, err := transform.Apply(ctx, r, tree, extractMap([]string{"Created"}, nil, true))
		refusedAs(t, err, "private-method", fmt.Sprintf("%s/model.go:%d", modelDir, lineOf(t, source, "isEvent()")))
	})

	t.Run("a conversion cannot cross a moved private struct", func(t *testing.T) {
		t.Parallel()
		source := `package model

type Moved struct{ private string }
type Other Moved
func Convert(v Moved) Other { return Other(v) }
`
		r, _, tree := repo(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", modelDir + "/model.go": source})
		_, err := transform.Apply(ctx, r, tree, extractMap([]string{"Moved"}, nil, true))
		refusal := refusedAs(t, err, "private-method", fmt.Sprintf("%s/model.go:%d", modelDir, lineOf(t, source, "Other(v)")))
		testrepo.Contains(t, "the refusal", refusal.Reason, "Moved", "Other")
	})

	t.Run("the destination cannot reach itself through a moved import", func(t *testing.T) {
		t.Parallel()
		source := `package model

import "example.com/m/y"

type Moved struct{}
func (Moved) Label() string { return y.Label }
`
		files := map[string]string{
			"go.mod":                    "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":      source,
			"y/y.go":                    "package y\n\nimport \"example.com/m/wire/anchors\"\n\nconst Label = anchors.Label\n",
			anchorsDir + "/existing.go": "package anchors\n\nconst Label = \"anchor\"\n",
		}
		r, _, tree := repo(t, files)
		_, err := transform.Apply(ctx, r, tree, extractMap([]string{"Moved"}, nil, true))
		refusedAs(t, err, "import-cycle", fmt.Sprintf("%s/model.go:%d", modelDir, lineOf(t, source, "y.Label")))
	})

	t.Run("the destination cannot reach the source through another package", func(t *testing.T) {
		t.Parallel()
		files := map[string]string{
			"go.mod":                    "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":      "package model\n\ntype Moved struct{}\n",
			"internal/x/x.go":           "package x\n\nimport \"example.com/m/internal/model\"\n\nvar Value = model.Moved{}\n",
			anchorsDir + "/existing.go": "package anchors\n\nimport \"example.com/m/internal/x\"\n\nvar _ = x.Value\n",
		}
		r, _, tree := repo(t, files)
		_, err := transform.Apply(ctx, r, tree, extractMap([]string{"Moved"}, nil, true))
		refusedAs(t, err, "import-cycle", anchorsDir+"/existing.go:3")
	})

	t.Run("a local generic import that uses a standard package carries", func(t *testing.T) {
		t.Parallel()
		source := `package model

import "example.com/m/value"

type Anchor struct{}
func (Anchor) label() string { return "anchor" }
type Unmoved struct{}
func (Unmoved) label() string { return "unmoved" }
func Label(u Unmoved) string { return value.Keep(u).label() }
`
		files := map[string]string{
			"go.mod":               "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go": source,
			"value/value.go":       "package value\n\nimport \"io\"\n\nvar Discard = io.Discard\n\nfunc Keep[T any](v T) T { return v }\n",
		}
		r, dir, tree := repo(t, files)
		got, err := transform.Apply(ctx, r, tree, extractMap([]string{"Anchor"}, nil, true))
		if err != nil {
			t.Fatal(err)
		}
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))
	})

	t.Run("an unresolved package selector is not a private method", func(t *testing.T) {
		t.Parallel()
		source := `package model

import cmp "example.com/third/cmp"

type Anchor struct{}
func (Anchor) equal() bool { return true }
func Same() bool { return cmp.equal(1, 1) }
`
		r, _, tree := repo(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", modelDir + "/model.go": source})
		if _, err := transform.Apply(ctx, r, tree, extractMap([]string{"Anchor"}, nil, true)); err != nil {
			t.Fatalf("Apply = %v, want no refusal for cmp.equal", err)
		}
	})

	t.Run("a test-only member name does not match production code", func(t *testing.T) {
		t.Parallel()
		source := `package model

import "example.com/m/value"

type Anchor struct{}
type Unmoved struct{}
func (Unmoved) label() string { return "unmoved" }
func Label(u Unmoved) string { return value.Keep(u).label() }
`
		files := map[string]string{
			"go.mod":                     "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":       source,
			modelDir + "/anchor_test.go": "package model\n\nfunc (Anchor) label() string { return \"test\" }\n",
			"value/value.go":             "package value\n\nimport \"io\"\n\nvar Discard = io.Discard\n\nfunc Keep[T any](v T) T { return v }\n",
		}
		m := extractMap([]string{"Anchor"}, nil, true)
		m.Sources = append(m.Sources, modelDir+"/anchor_test.go")
		m.Destinations = append(m.Destinations, anchorsDir+"/anchor_test.go")
		r, dir, tree := repo(t, files)
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil {
			t.Fatal(err)
		}
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))
	})

	t.Run("a key of another package's literal is a field or a moved name by its type", func(t *testing.T) {
		t.Parallel()
		source := `package model

import "example.com/m/value"

type Scopes []string
type Unmoved struct{ Held Scopes }
const Mark = "mark"
var Names = value.Table{Mark: 1}
func Keep(names []string) value.Credential { return value.Credential{Scopes: names} }
`
		m := extractMap([]string{"Scopes"}, nil, false)
		m.Consts = []string{"Mark"}
		r, dir, tree := repo(t, map[string]string{
			"go.mod":               "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go": source,
			"value/value.go":       "package value\n\ntype Credential struct{ Scopes []string }\ntype Table map[string]int\n",
		})
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil {
			t.Fatal(err)
		}
		moved := testrepo.Show(t, dir, got, modelDir+"/model.go")
		testrepo.Contains(t, modelDir+"/model.go", moved, "value.Credential{Scopes: names}", "Held anchors.Scopes", "value.Table{anchors.Mark: 1}")
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))
	})

	t.Run("an external package name survives an edited file", func(t *testing.T) {
		t.Parallel()
		source := `package model

import "k8s.io/api/core/v1"

type Moved struct{}
func Pod() v1.Pod { return v1.Pod{} }
`
		r, dir, tree := repo(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", modelDir + "/model.go": source})
		got, err := transform.Apply(ctx, r, tree, extractMap([]string{"Moved"}, nil, true))
		if err != nil {
			t.Fatal(err)
		}
		testrepo.Contains(t, modelDir+"/model.go", testrepo.Show(t, dir, got, modelDir+"/model.go"), `"k8s.io/api/core/v1"`)
	})
	t.Run("a missing Go tool explains unresolved members", func(t *testing.T) {
		source := `package model

import "io"

type Anchor struct{}
func (Anchor) label() string { return "anchor" }
func Check() { _ = io.Discard.label }
`
		r, _, tree := repo(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", modelDir + "/model.go": source})
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		_, err := transform.Apply(ctx, r, tree, extractMap([]string{"Anchor"}, nil, true))
		refusal := refusedAs(t, err, "unresolved-member", modelDir+"/model.go:7")
		testrepo.Contains(t, "the refusal", refusal.Reason, "installed Go tool could not be read")
	})
	t.Run("a test-only member does not match an unresolved production selector", func(t *testing.T) {
		source := `package model

import "io"

type Anchor struct{}
func Check() { _ = io.Discard.label }
`
		files := map[string]string{
			"go.mod":                     "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":       source,
			modelDir + "/anchor_test.go": "package model\n\nfunc (Anchor) label() string { return \"test\" }\n",
		}
		m := extractMap([]string{"Anchor"}, nil, true)
		m.Sources = append(m.Sources, modelDir+"/anchor_test.go")
		m.Destinations = append(m.Destinations, anchorsDir+"/anchor_test.go")
		r, _, tree := repo(t, files)
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		if _, err := transform.Apply(ctx, r, tree, m); err != nil {
			t.Fatalf("Apply = %v, want no production match for the test-only label", err)
		}
	})
}

func TestGoExtractRefusalKindsNameOffendingLines(t *testing.T) {
	t.Parallel()
	base := func(files map[string]string) map[string]string {
		files["go.mod"] = "module example.com/m\n\ngo 1.27\n"
		return files
	}
	const waitTable = "package wait\n\n// Table maps kinds to names.\ntype Table map[int]string\n"
	kindMark := extractMap(nil, nil, false)
	kindMark.Consts = []string{"KindMark"}
	for _, tc := range []struct {
		name, kind, subject, reason string
		files                       map[string]string
		m                           manifest.Manifest
	}{
		{
			name: "cgo", kind: "cgo", subject: modelDir + "/model.go:5",
			files: base(map[string]string{modelDir + "/model.go": "package model\n\nimport \"C\"\n\ntype Anchor struct{}\n"}),
			m:     extractMap([]string{"Anchor"}, nil, true),
		},
		{
			name: "dot import", kind: "dot-import", subject: modelDir + "/model.go:3",
			files: base(map[string]string{modelDir + "/model.go": "package model\n\nimport . \"fmt\"\n\ntype Anchor struct{}\n"}),
			m:     extractMap([]string{"Anchor"}, nil, true),
		},
		{
			name: "import cycle", kind: "import-cycle", subject: anchorsDir + "/other.go:3",
			files: base(map[string]string{
				modelDir + "/model.go":   "package model\n\ntype Anchor struct{}\n",
				anchorsDir + "/other.go": "package anchors\n\nimport \"example.com/m/internal/model\"\n\nvar _ = model.Anchor{}\n",
			}),
			m: extractMap([]string{"Anchor"}, nil, true),
		},
		{
			name: "destination import", kind: "destination-import", subject: modelDir + "/model.go:5",
			files: base(map[string]string{modelDir + "/model.go": "package model\n\nimport anchors \"example.com/m/wire/anchors\"\n\nfunc Move() { _ = anchors.Name }\n"}),
			m:     extractMap(nil, []string{"Move"}, true),
		},
		{
			name: "unknown import", kind: "unknown-import", subject: modelDir + "/model.go:4",
			files: base(map[string]string{modelDir + "/model.go": "package model\n\nimport (\n\t\"example.com/a/foo-go\"\n\t\"example.com/b/bar-go\"\n)\n\nfunc Move() { _, _ = x.Value, y.Value }\n"}),
			m:     extractMap(nil, []string{"Move"}, true),
		},
		{
			name: "import conflict", kind: "import-conflict", subject: modelDir + "/b.go:5",
			files: base(map[string]string{
				modelDir + "/a.go": "package model\n\nimport one \"example.com/shared/pkg\"\n\nfunc First() { _ = one.Value }\n",
				modelDir + "/b.go": "package model\n\nimport two \"example.com/shared/pkg\"\n\nfunc Second() { _ = two.Value }\n",
			}),
			m: extractMap(nil, []string{"First", "Second"}, true),
		},
		{
			name: "declaration kind", kind: "declaration-kind", subject: modelDir + "/model.go:3",
			files: base(map[string]string{modelDir + "/model.go": "package model\n\nfunc Anchor() {}\n"}),
			m:     extractMap([]string{"Anchor"}, nil, true),
		},
		{
			name: "unparsable", kind: "unparsable", subject: modelDir + "/model.go:3",
			files: base(map[string]string{modelDir + "/model.go": "package model\n\nfunc Anchor( {\n"}),
			m:     extractMap(nil, []string{"Anchor"}, true),
		},
		{
			name: "unresolved member", kind: "unresolved-member", subject: modelDir + "/model.go:7",
			files: base(map[string]string{modelDir + "/model.go": "package model\n\nimport \"io\"\n\ntype Anchor struct{}\nfunc (Anchor) label() string { return \"anchor\" }\nfunc Check() { _ = io.Discard.label }\n"}),
			m:     extractMap([]string{"Anchor"}, nil, true),
		},
		{
			name: "literal key of an unread type", kind: "unresolved-reference", subject: modelDir + "/model.go:9", reason: "Names uses KindMark as the key of a literal",
			files: base(map[string]string{
				modelDir + "/model.go": "package model\n\nimport \"example.com/other/wait\"\n\n// KindMark is the mark kind.\nconst KindMark = 1\n\n// Names names the kinds.\nvar Names = wait.Table{KindMark: \"mark\"}\n",
			}),
			m: kindMark,
		},
		{
			name: "name in an unchecked function literal", kind: "unresolved-reference", subject: modelDir + "/model.go:9", reason: "Names uses KindMark inside a function literal",
			files: base(map[string]string{
				"internal/wait/wait.go": waitTable,
				modelDir + "/model.go":  "package model\n\nimport \"example.com/m/internal/wait\"\n\n// KindMark is the mark kind.\nconst KindMark = 1\n\n// Names names the kinds.\nvar Names = wait.Table{func() int { return KindMark }(): \"mark\"}\n",
			}),
			m: kindMark,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, _, tree := repo(t, tc.files)
			got, err := transform.Apply(testrepo.Context(t.Context()), r, tree, tc.m)
			refusal := refusedAs(t, err, tc.kind, tc.subject)
			if !strings.Contains(refusal.Reason, tc.reason) {
				t.Fatalf("the refusal does not say %q: %v", tc.reason, refusal)
			}
			if got != "" {
				t.Fatalf("Apply = %s with its refusal; want no tree", got)
			}
		})
	}
}

func TestGoExtractSecondReviewRegressions(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())

	t.Run("destination external tests do not create import cycles", func(t *testing.T) {
		t.Parallel()
		files := map[string]string{
			"go.mod":                       "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":         "package model\n\ntype Anchor struct{}\n",
			anchorsDir + "/anchor_test.go": "package anchors_test\n\nimport (\n\t\"example.com/m/internal/model\"\n\t\"example.com/m/wire/anchors\"\n)\n\nvar _ = model.Anchor{}\nvar _ = anchors.Anchor{}\n",
		}
		r, dir, tree := repo(t, files)
		got, err := transform.Apply(ctx, r, tree, extractMap([]string{"Anchor"}, nil, true))
		if err != nil {
			t.Fatal(err)
		}
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))
	})

	t.Run("unnamed private structs cannot remain identical", func(t *testing.T) {
		t.Parallel()
		source := "package model\n\ntype Anchor struct{ private struct{ nested string } }\nvar _ struct{ private struct{ nested string } } = Anchor{}\n"
		r, _, tree := repo(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", modelDir + "/model.go": source})
		_, err := transform.Apply(ctx, r, tree, extractMap([]string{"Anchor"}, nil, true))
		refusedAs(t, err, "private-method", modelDir+"/model.go:4")
	})

	t.Run("rewritten importers cannot close an existing destination cycle", func(t *testing.T) {
		t.Parallel()
		files := map[string]string{
			"go.mod":                 "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":   "package model\n\ntype Anchor struct{}\n",
			"internal/x/x.go":        "package x\n\nimport \"example.com/m/internal/model\"\n\nvar Value = model.Anchor{}\n",
			anchorsDir + "/other.go": "package anchors\n\nimport \"example.com/m/internal/x\"\n\nvar _ = x.Value\n",
		}
		r, _, tree := repo(t, files)
		_, err := transform.Apply(ctx, r, tree, extractMap([]string{"Anchor"}, nil, false))
		refusedAs(t, err, "import-cycle", anchorsDir+"/other.go:3")
	})

	t.Run("moved internal test imports cannot close a cycle", func(t *testing.T) {
		t.Parallel()
		files := map[string]string{
			"go.mod":                     "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":       "package model\n\ntype Anchor struct{}\n",
			modelDir + "/anchor_test.go": "package model\n\nimport \"example.com/m/y\"\n\nvar _ = y.Value\n",
			"y/y.go":                     "package y\n\nimport \"example.com/m/wire/anchors\"\n\nvar Value = anchors.Existing{}\n",
			anchorsDir + "/other.go":     "package anchors\n\ntype Existing struct{}\n",
		}
		m := extractMap([]string{"Anchor"}, nil, true)
		m.Sources = append(m.Sources, modelDir+"/anchor_test.go")
		m.Destinations = append(m.Destinations, anchorsDir+"/anchor_test.go")
		r, _, tree := repo(t, files)
		_, err := transform.Apply(ctx, r, tree, m)
		refusedAs(t, err, "import-cycle", modelDir+"/anchor_test.go:3")
	})

	t.Run("destination methods cannot satisfy a moved interface", func(t *testing.T) {
		t.Parallel()
		files := map[string]string{
			"go.mod":                 "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":   "package model\n\ntype Event interface{ isEvent() }\n",
			anchorsDir + "/other.go": "package anchors\n\ntype Deleted struct{}\nfunc (Deleted) isEvent() {}\n",
		}
		r, _, tree := repo(t, files)
		_, err := transform.Apply(ctx, r, tree, extractMap([]string{"Event"}, nil, true))
		refusedAs(t, err, "private-method", anchorsDir+"/other.go:4")
	})

	t.Run("a second module of the same path leaves the source module's imports typed", func(t *testing.T) {
		t.Parallel()
		source := "package model\n\nimport \"example.com/m/value\"\n\ntype Anchor struct{}\nfunc (Anchor) label() string { return \"anchor\" }\ntype Unmoved struct{}\nfunc (Unmoved) label() string { return \"unmoved\" }\nfunc Label(u Unmoved) string { return value.Keep(u).label() }\n"
		files := map[string]string{
			"go.mod":                       "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":         source,
			"value/value.go":               "package value\n\nfunc Keep[T any](v T) T { return v }\n",
			"a/testdata/m/go.mod":          "module example.com/m\n\ngo 1.27\n",
			"a/testdata/m/value/value.go":  "package value\n\nfunc Keep[T any](v T) string { return \"\" }\n",
			"zz/testdata/m/go.mod":         "module example.com/m\n\ngo 1.27\n",
			"zz/testdata/m/value/value.go": "package value\n\nfunc Keep[T any](v T) string { return \"\" }\n",
		}
		r, _, tree := repo(t, files)
		if _, err := transform.Apply(ctx, r, tree, extractMap([]string{"Anchor"}, nil, true)); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a test's copy of another module leaves that module's imports typed", func(t *testing.T) {
		t.Parallel()
		source := "package model\n\nimport \"example.com/lib/value\"\n\ntype Anchor struct{}\nfunc (Anchor) label() string { return \"anchor\" }\ntype Unmoved struct{}\nfunc (Unmoved) label() string { return \"unmoved\" }\nfunc Label(u Unmoved) string { return value.Keep(u).label() }\n"
		files := map[string]string{
			"go.mod":                        "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":          source,
			"lib/go.mod":                    "module example.com/lib\n\ngo 1.27\n",
			"lib/value/value.go":            "package value\n\nfunc Keep[T any](v T) T { return v }\n",
			"a/testdata/lib/go.mod":         "module example.com/lib\n\ngo 1.27\n",
			"a/testdata/lib/value/value.go": "package value\n\nfunc Keep[T any](v T) string { return \"\" }\n",
		}
		r, _, tree := repo(t, files)
		if _, err := transform.Apply(ctx, r, tree, extractMap([]string{"Anchor"}, nil, true)); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("partially typed local imports retain resolved members", func(t *testing.T) {
		t.Parallel()
		source := "package model\n\nimport \"example.com/m/value\"\n\ntype Anchor struct{}\nfunc (Anchor) label() string { return \"anchor\" }\ntype Unmoved struct{}\nfunc (Unmoved) label() string { return \"unmoved\" }\nfunc Label(u Unmoved) string { return value.Keep(u).label() }\n"
		files := map[string]string{
			"go.mod":               "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go": source,
			"value/value.go":       "package value\n\nimport \"example.com/third/missing\"\n\nvar _ = missing.Value\nfunc Keep[T any](v T) T { return v }\n",
		}
		r, _, tree := repo(t, files)
		if _, err := transform.Apply(ctx, r, tree, extractMap([]string{"Anchor"}, nil, true)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestGoExtractThirdReviewRegressions(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	const movedExternal = modelDir + "/anchor_ext_test.go"
	withMovedExternal := func(m manifest.Manifest) manifest.Manifest {
		m.Sources = append(m.Sources, movedExternal)
		m.Destinations = append(m.Destinations, anchorsDir+"/anchor_ext_test.go")
		return m
	}

	t.Run("a moved external test and a destination external test cannot both declare a name", func(t *testing.T) {
		t.Parallel()
		files := map[string]string{
			"go.mod":                     "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":       "package model\n\ntype Anchor struct{}\n",
			movedExternal:                "package model_test\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) { m.Run() }\n",
			anchorsDir + "/main_test.go": "package anchors_test\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) { m.Run() }\n",
		}
		r, _, tree := repo(t, files)
		_, err := transform.Apply(ctx, r, tree, withMovedExternal(extractMap([]string{"Anchor"}, nil, true)))
		refusedAs(t, err, "occupied-destination", anchorsDir+"/main_test.go:5")
	})

	t.Run("a build-constrained destination file cannot declare a moved name", func(t *testing.T) {
		t.Parallel()
		files := map[string]string{
			"go.mod":                       "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":         "package model\n\ntype Anchor struct{}\n",
			anchorsDir + "/other_linux.go": "//go:build linux\n\npackage anchors\n\ntype Anchor struct{}\n",
		}
		r, _, tree := repo(t, files)
		_, err := transform.Apply(ctx, r, tree, extractMap([]string{"Anchor"}, nil, true))
		refusedAs(t, err, "occupied-destination", anchorsDir+"/other_linux.go:5")
	})

	t.Run("a moved external test may import the destination", func(t *testing.T) {
		t.Parallel()
		files := map[string]string{
			"go.mod":                 "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":   "package model\n\ntype Anchor struct{}\n",
			movedExternal:            "package model_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/wire/anchors\"\n)\n\nfunc TestExisting(t *testing.T) { _ = anchors.Existing{} }\n",
			anchorsDir + "/other.go": "package anchors\n\ntype Existing struct{}\n",
		}
		r, dir, tree := repo(t, files)
		got, err := transform.Apply(ctx, r, tree, withMovedExternal(extractMap([]string{"Anchor"}, nil, true)))
		if err != nil {
			t.Fatal(err)
		}
		testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, dir, got))
	})

	t.Run("a moved name declared twice beside an unnamed private struct does not panic", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, map[string]string{
			"go.mod":                "module example.com/m\n\ngo 1.27\n",
			modelDir + "/model.go":  "package model\n\ntype Anchor struct{ private string }\n\nvar _ struct{ private string } = struct{ private string }{}\n",
			modelDir + "/model2.go": "package model\n\ntype Anchor struct{ other string }\n",
		})
		_, err := transform.Apply(ctx, r, tree, extractMap([]string{"Anchor"}, nil, true))
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) {
			t.Fatalf("want a refusal, got %v", err)
		}
	})
}
