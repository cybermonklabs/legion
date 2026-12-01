package carry_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

const (
	anchorsID     = "20261201120000-anchors"
	modelDir      = "internal/model"
	anchorsDir    = "wire/anchors"
	anchorsFile   = anchorsDir + "/anchor.go"
	modelImport   = "example.com/m/internal/model"
	anchorsImport = "example.com/m/wire/anchors"
)

// anchorsMap is the scripted-carry trial's move, with its names in the map: the anchor types and
// their decoder out of package model into package anchors, with their test file, leaving
// //go:fix inline forwarders at model.
func anchorsMap() manifest.Manifest {
	return manifest.Manifest{
		ID: anchorsID, Kind: manifest.GoDeclExtract,
		Sources:       []string{modelDir, modelDir + "/anchor_test.go"},
		Destinations:  []string{anchorsFile, anchorsDir + "/anchor_test.go"},
		SourcePackage: modelImport, DestPackage: anchorsImport,
		Types: []string{"Anchor", "AnchorInput"}, Funcs: []string{"DecodeAnchor"},
		Aliases: true,
		Reads:   []string{modelDir},
		Writes:  []string{modelDir, anchorsDir},
	}
}

const (
	anchorStruct = "// Anchor identifies a document mark at a particular named version.\ntype Anchor struct {\n\tArtifactID string `json:\"artifact_id\"`\n\tVersion    int    `json:\"version\"`\n\tQuote      string `json:\"quote\"`\n}\n"
	anchorInput  = "// AnchorInput selects document text by quote.\ntype AnchorInput struct {\n\tArtifact string  `json:\"artifact\"`\n\tQuote    *string `json:\"quote,omitempty\"`\n}\n"
	unmoved      = "// Unmoved stays in model.\ntype Unmoved struct {\n\tID string\n}\n"
	decodeAnchor = "// DecodeAnchor decodes a stored anchor row.\nfunc DecodeAnchor(data []byte, anchor *Anchor) error {\n\tif err := json.Unmarshal(data, anchor); err != nil {\n\t\treturn errors.New(\"decode the anchor\")\n\t}\n\treturn nil\n}\n"
)

// modelSource is model.go made of its declarations, in order.
func modelSource(decls ...string) string {
	return "package model\n\nimport (\n\t\"encoding/json\"\n\t\"errors\"\n)\n\n" + strings.Join(decls, "\n")
}

func extractBase() map[string]string {
	return map[string]string{
		"go.mod":                     "module example.com/m\n\ngo 1.27\n",
		modelDir + "/model.go":       modelSource(anchorStruct, decodeAnchor, unmoved, anchorInput),
		modelDir + "/anchor_test.go": "package model\n\nimport \"testing\"\n\nfunc TestDecodeAnchor(t *testing.T) {\n\tvar a Anchor\n\tif err := DecodeAnchor([]byte(`{\"version\": 3}`), &a); err != nil || a.Version != 3 {\n\t\tt.Fatalf(\"DecodeAnchor = %v, %v\", a, err)\n\t}\n}\n",
		"api/api.go":                 "package api\n\nimport \"" + modelImport + "\"\n\n// Decode decodes one anchor.\nfunc Decode(data []byte) (model.Anchor, error) {\n\tvar a model.Anchor\n\terr := model.DecodeAnchor(data, &a)\n\treturn a, err\n}\n",
	}
}

// extract is a history with the anchor move on main: B holds package model; U is the move as a
// move pull request makes it, and after it whatever main then changed in package anchors; H is a
// branch from B, checked out.
type extract struct {
	dir, base, upstream, head string
	repo                      *gitx.Repo
}

// newExtract builds the history. onMain edits the moved anchor.go after the move (nil for no
// commit after the move); branch holds H's files over B.
func newExtract(t *testing.T, onMain func(anchors string) string, branch map[string]string) extract {
	t.Helper()
	dir := testrepo.Init(t, extractBase())
	r := openRepo(t, dir)
	h := extract{dir: dir, repo: r, base: testrepo.Git(t, dir, "rev-parse", "HEAD")}
	h.upstream = testrepo.MoveCommit(t, r, h.base, anchorsMap())
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", h.upstream)
	if onMain != nil {
		testrepo.Git(t, dir, "reset", "-q", "--hard", "main")
		h.upstream = testrepo.Commit(t, dir, map[string]string{anchorsFile: onMain(testrepo.Show(t, dir, "main", anchorsFile) + "\n")}, nil, "main edits the moved anchors")
	}
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", h.base)
	h.head = testrepo.Commit(t, dir, branch, nil, "branch work")
	return h
}

// nodeBranch is the trial's control branch: a new field on Anchor, a new file holding a method on
// Anchor that reads it, a new caller in another package of the method through the old import
// path, and an edit of a declaration the move leaves.
func nodeBranch() map[string]string {
	anchor := strings.Replace(anchorStruct, "\tQuote      string `json:\"quote\"`\n", "\tQuote      string `json:\"quote\"`\n\tNode       string `json:\"node\"`\n", 1)
	return map[string]string{
		modelDir + "/model.go":       modelSource(anchor, decodeAnchor, strings.Replace(unmoved, "\tID string\n", "\tID   string\n\tName string\n", 1), anchorInput),
		modelDir + "/anchor_node.go": "package model\n\n// NodeOf is the block the anchor names.\nfunc (a Anchor) NodeOf() string { return a.Node }\n",
		"carryprobe/probe.go":        "package carryprobe\n\nimport \"" + modelImport + "\"\n\n// Probe is an anchor's node, through the old import path.\nvar Probe = model.Anchor{Node: \"n\"}.NodeOf()\n",
	}
}

// renameDecodeError is main's edit of the moved decoder after the move.
func renameDecodeError(anchors string) string {
	return strings.Replace(anchors, `"decode the anchor"`, `"decode the stored anchor"`, 1)
}

// lineOf is the 1-based line of content that holds needle, failing the test where none does.
func lineOf(t *testing.T, content, needle string) int {
	t.Helper()
	i := strings.Index(content, needle)
	if i < 0 {
		t.Fatalf("no line holds %q:\n%s", needle, content)
	}
	return strings.Count(content[:i], "\n") + 1
}

// A branch that adds a field to a moved type, a method on it in a new file and a caller of the
// method through the old import path, and edits a declaration the move leaves, carries clean
// over the move and main's later edit of the moved decoder: the field and the method end in
// package anchors beside main's edit, model keeps //go:fix inline forwarders, and the carried
// tree builds and vets. An ordinary merge and a merge of T(H) over the untransformed base both
// conflict; a two-sided edit of a moved declaration conflicts in the destination.
func TestTransformedBaseCarryGoExtract(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	h := newExtract(t, renameDecodeError, nodeBranch())
	o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
	if o.err != nil || o.code != 0 {
		t.Fatalf("the carry did not carry clean:\n%s", o)
	}
	if !slices.Equal(o.result.Moves, []string{anchorsID}) {
		t.Fatalf("Moves = %v, want [%s]", o.result.Moves, anchorsID)
	}
	if p1, p2 := testrepo.Git(t, h.dir, "rev-parse", "HEAD^1"), testrepo.Git(t, h.dir, "rev-parse", "HEAD^2"); p1 != h.head || p2 != h.upstream {
		t.Fatalf("the carry's merge has parents %s %s, want H %s and U %s", p1, p2, h.head, h.upstream)
	}
	if status := testrepo.Git(t, h.dir, "status", "--porcelain"); status != "" {
		t.Fatalf("the checkout is not clean after the carry: %s", status)
	}
	anchors := testrepo.Show(t, h.dir, "HEAD", anchorsFile)
	for _, want := range []string{"\tNode       string `json:\"node\"`\n", "// NodeOf is the block the anchor names.\nfunc (a Anchor) NodeOf() string { return a.Node }", `"decode the stored anchor"`, "type AnchorInput struct"} {
		if !strings.Contains(anchors, want) {
			t.Fatalf("%s has no %q:\n%s", anchorsFile, want, anchors)
		}
	}
	model := testrepo.Show(t, h.dir, "HEAD", modelDir+"/model.go")
	for _, want := range []string{"//go:fix inline\ntype Anchor = anchors.Anchor", "//go:fix inline\ntype AnchorInput = anchors.AnchorInput", "return anchors.DecodeAnchor(data, anchor)", "\tID   string\n\tName string\n"} {
		if !strings.Contains(model, want) {
			t.Fatalf("%s/model.go has no %q:\n%s", modelDir, want, model)
		}
	}
	paths := testrepo.Paths(t, h.dir, "HEAD")
	if slices.Contains(paths, modelDir+"/anchor_node.go") || slices.Contains(paths, modelDir+"/anchor_test.go") || !slices.Contains(paths, anchorsDir+"/anchor_test.go") || !slices.Contains(paths, "carryprobe/probe.go") {
		t.Fatalf("the carried tree holds %v", paths)
	}
	testrepo.GoBuildVet(t, testrepo.CheckoutTree(t, h.dir, "HEAD"))

	plain := t.TempDir()
	testrepo.Git(t, plain, "clone", "-q", "--no-local", h.dir, ".")
	testrepo.Git(t, plain, "checkout", "-q", h.head)
	if out, err := testrepo.Try(plain, "git", "merge", "--no-edit", "origin/main"); err == nil {
		t.Fatalf("an ordinary git merge of the same commits merged clean, so this test shows nothing the carry adds:\n%s", out)
	}
	loaded, err := manifest.Enumerate(ctx, h.repo, h.base, h.upstream)
	if err != nil {
		t.Fatal(err)
	}
	headSide, err := transform.Compose(ctx, h.repo, h.head+"^{tree}", loaded)
	if err != nil {
		t.Fatal(err)
	}
	if shortcut, err := h.repo.MergeTree(ctx, h.base, h.upstream, headSide); err != nil || shortcut.Clean {
		t.Fatalf("T(H) merged with U over the untransformed base B is clean (%v), so this test cannot tell the carry from the head-only shortcut", err)
	}

	t.Run("in a jj workspace the carry gives the same tree", func(t *testing.T) {
		testrepo.RequireJJ(t)
		want := testrepo.Git(t, h.dir, "rev-parse", "HEAD^{tree}")
		for _, mode := range []string{"--colocate", "--no-colocate"} {
			t.Run(mode, func(t *testing.T) {
				ws := filepath.Join(t.TempDir(), "ws")
				testrepo.JJ(t, filepath.Dir(ws), "git", "clone", mode, h.dir, ws)
				testrepo.JJ(t, ws, "new", h.head)
				if o := runCarry(t, carry.Options{Dir: ws}); o.err != nil || o.code != 0 {
					t.Fatalf("the jj carry did not carry clean:\n%s", o)
				}
				merge := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@-", "-T", "commit_id")
				got, err := openRepo(t, ws).Tree(ctx, merge)
				if err != nil || got != want {
					t.Fatalf("the jj carry gave tree %s (%v), the git carry %s", got, err, want)
				}
				noLeftovers(t, ws)
			})
		}
	})

	t.Run("a two-sided edit of a moved declaration conflicts in the destination", func(t *testing.T) {
		tagOnMain := func(anchors string) string {
			return strings.Replace(anchors, "`json:\"artifact_id\"`", "`json:\"artifact\"`", 1)
		}
		branch := modelSource(strings.Replace(anchorStruct, "`json:\"artifact_id\"`", "`json:\"document_id\"`", 1), decodeAnchor, unmoved, anchorInput)
		h := newExtract(t, tagOnMain, map[string]string{modelDir + "/model.go": branch})
		o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
		if o.err != nil || o.code != 2 || !slices.Equal(o.result.Conflicted, []string{anchorsFile}) {
			t.Fatalf("want exit 2 with %s alone conflicted:\n%s\nconflicted %v", anchorsFile, o, o.result.Conflicted)
		}
		if content := testrepo.Read(t, h.dir, anchorsFile); !strings.Contains(content, "<<<<<<< ") || !strings.Contains(content, "document_id") || !strings.Contains(content, `json:"artifact"`) {
			t.Fatalf("%s does not hold both sides in conflict markers:\n%s", anchorsFile, content)
		}
	})
}

// The trial's #2653 AnchorBox case: a branch adds fields of new model types to both moved types.
// The move cannot take the new types along, so the carry refuses before writing, naming each use.
func TestCarryRefusesUnmovedDependency(t *testing.T) {
	testrepo.Isolate(t)
	anchor := strings.Replace(anchorStruct, "\tQuote      string `json:\"quote\"`\n", "\tQuote      string `json:\"quote\"`\n\tBox        *AnchorBox `json:\"box,omitempty\"`\n", 1)
	input := strings.Replace(anchorInput, "\tQuote    *string `json:\"quote,omitempty\"`\n", "\tQuote    *string `json:\"quote,omitempty\"`\n\tBox      *AnchorBoxInput `json:\"box,omitempty\"`\n", 1)
	branch := modelSource(anchor, decodeAnchor, unmoved, input,
		"// AnchorBox is a box drawn over part of a picture.\ntype AnchorBox struct{ X, Y int }\n",
		"// AnchorBoxInput is the box a request draws.\ntype AnchorBoxInput struct{ X, Y int }\n")
	h := newExtract(t, nil, map[string]string{modelDir + "/model.go": branch})
	o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
	refused(t, o, "unmoved-dependency", h.dir, h.head, "")
	for _, use := range []struct{ decl, field, dependency string }{{"Anchor", "\tBox        *AnchorBox", "AnchorBox"}, {"AnchorInput", "\tBox      *AnchorBoxInput", "AnchorBoxInput"}} {
		want := fmt.Sprintf("%s/model.go:%d: %s uses %s", modelDir, lineOf(t, branch, use.field), use.decl, use.dependency)
		if !strings.Contains(o.printed, want) {
			t.Fatalf("the refusal does not list %q:\n%s", want, o)
		}
	}
}

// An unexported method a branch adds on a moved type moves with the type, out of reach of the old
// package's callers; a method a test file of the old package adds on a moved type would be a
// method on an alias. Each is refused before writing, every offending line listed.
func TestCarryRefusesPrivateOrTestMethod(t *testing.T) {
	testrepo.Isolate(t)
	t.Run("an unexported method called from the old package", func(t *testing.T) {
		private := "package model\n\nfunc (a Anchor) privateCarryMethod() string { return a.Quote }\n\n// UsesPrivateCarryMethod stays in model.\nfunc UsesPrivateCarryMethod(a Anchor) string { return a.privateCarryMethod() }\n"
		caller := "package model\n\n// AlsoUses stays in model.\nfunc AlsoUses(a Anchor) string {\n\treturn a.privateCarryMethod() + \"!\"\n}\n"
		h := newExtract(t, nil, map[string]string{modelDir + "/private.go": private, modelDir + "/caller.go": caller})
		o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
		refused(t, o, "private-method", h.dir, h.head, "")
		for _, want := range []string{
			fmt.Sprintf("%s/private.go:%d: UsesPrivateCarryMethod calls privateCarryMethod, an unexported method of moved type Anchor", modelDir, lineOf(t, private, "return a.privateCarryMethod()")),
			fmt.Sprintf("%s/caller.go:%d: AlsoUses calls privateCarryMethod, an unexported method of moved type Anchor", modelDir, lineOf(t, caller, "return a.privateCarryMethod()")),
		} {
			if !strings.Contains(o.printed, want) {
				t.Fatalf("the refusal does not list %q:\n%s", want, o)
			}
		}
	})
	t.Run("a test-only receiver method on an alias", func(t *testing.T) {
		test := "package model\n\nimport \"testing\"\n\nfunc (a Anchor) CarryTestOnlyMethod() string { return a.Quote }\n\nfunc (a *AnchorInput) reset() { a.Artifact = \"\" }\n\nfunc TestCarry(t *testing.T) {\n\t_ = Anchor{}.CarryTestOnlyMethod()\n\t(&AnchorInput{}).reset()\n}\n"
		h := newExtract(t, nil, map[string]string{modelDir + "/carry_test.go": test})
		o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
		refused(t, o, "test-method", h.dir, h.head, "")
		for _, want := range []string{
			fmt.Sprintf("%s/carry_test.go:%d: method CarryTestOnlyMethod on moved type Anchor", modelDir, lineOf(t, test, "func (a Anchor) CarryTestOnlyMethod")),
			fmt.Sprintf("%s/carry_test.go:%d: method reset on moved type AnchorInput", modelDir, lineOf(t, test, "func (a *AnchorInput) reset")),
		} {
			if !strings.Contains(o.printed, want) {
				t.Fatalf("the refusal does not list %q:\n%s", want, o)
			}
		}
	})
}

// A branch that declares a moved name inside a grouped type (...) block beside a name the move
// leaves is refused before writing, as the trial's move.go refused a grouped anchor declaration,
// with every such line listed in one pass.
func TestCarryRefusesGroupedDeclaration(t *testing.T) {
	testrepo.Isolate(t)
	branch := "package model\n\nimport (\n\t\"encoding/json\"\n\t\"errors\"\n)\n\n" +
		"// The anchor and a type the move leaves.\ntype (\n\t// Anchor identifies a document mark.\n\tAnchor struct {\n\t\tArtifactID string `json:\"artifact_id\"`\n\t\tVersion    int    `json:\"version\"`\n\t\tQuote      string `json:\"quote\"`\n\t}\n\n\t// Unmoved stays in model.\n\tUnmoved struct{ ID string }\n)\n\n" +
		decodeAnchor + "\n" +
		"// The input and another type the move leaves.\ntype (\n\tAnchorInput struct{ Artifact string }\n\tOther       struct{}\n)\n"
	h := newExtract(t, nil, map[string]string{modelDir + "/model.go": branch})
	o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
	refused(t, o, "grouped-declaration", h.dir, h.head, "")
	for _, want := range []string{
		fmt.Sprintf("%s/model.go:%d: Anchor is declared in a grouped type (...) block with Unmoved", modelDir, lineOf(t, branch, "\tAnchor struct {")),
		fmt.Sprintf("%s/model.go:%d: AnchorInput is declared in a grouped type (...) block with Other", modelDir, lineOf(t, branch, "\tAnchorInput struct")),
	} {
		if !strings.Contains(o.printed, want) {
			t.Fatalf("the refusal does not list %q:\n%s", want, o)
		}
	}
}
