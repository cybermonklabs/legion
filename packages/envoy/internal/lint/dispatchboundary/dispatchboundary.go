package dispatchboundary

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const envoy = "github.com/sjawhar/envoy/"
const internal = envoy + "internal/"
const bus = internal + "bus"
const independent = internal + "dispatch/evals/independent"

var Analyzer = &analysis.Analyzer{
	Name: "dispatchboundary",
	Doc:  "keeps Dispatch on public Envoy packages and bus operations, and independent evaluation apart from its subject",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	pkg := pass.Pkg.Path()
	if !inPackage(pkg, internal+"dispatch") && !inPackage(pkg, envoy+"cmd/dispatch") {
		return nil, nil
	}
	checksIndependent := pkg == independent || pkg == independent+"/cmd"
	files := make(map[*token.File]map[string]bool, len(pass.Files))
	for _, file := range pass.Files {
		source := pass.Fset.File(file.Pos())
		if strings.HasSuffix(filepath.Base(source.Name()), "_test.go") {
			continue
		}
		allows := fileAllowances(pass, file.Doc)
		files[source] = allows
		for _, spec := range file.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return nil, err
			}
			if !allowsImport(path) && !allows["import "+path] {
				pass.Reportf(spec.Pos(), "Dispatch cannot import %s; use Envoy's public packages", path)
			}
			if testHelper(path) {
				pass.Reportf(spec.Pos(), "Dispatch cannot import %s outside _test.go files: it is a test helper", path)
			}
			if checksIndependent && strings.HasPrefix(path, envoy) && path != independent {
				pass.Reportf(spec.Pos(), "independent evaluation cannot import %s", path)
			}
		}
	}
	for use, selection := range pass.TypesInfo.Selections {
		allows, production := files[pass.Fset.File(use.Pos())]
		if !production {
			continue
		}
		if member := rawBusMember(selection.Obj()); member != "" && !allows["handle bus.Client."+member] {
			pass.Reportf(use.Sel.Pos(), "Dispatch cannot use raw bus.Client.%s; use the public bus operations", member)
		}
	}
	return nil, nil
}

func inPackage(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}

func allowsImport(path string) bool {
	if !strings.HasPrefix(path, envoy+"internal") || strings.HasPrefix(path, internal+"dispatch/") || strings.HasPrefix(path, internal+"cipher/") {
		return true
	}
	switch strings.TrimPrefix(path, internal) {
	case "contracts", "ciphertoken", "cipherclient",
		"buildversion", "nettimeout", "metrics", "pglisten", "pgmigrate", "redact", "fold",
		"oidc", "principal", "redirects", "weborigin", "githubappjwt", "googleidentity", "serverwait",
		"legionclaim", "ratelimit", "logging", "statetoken", "githubrepo",
		"testwait", "testcleanup", "logtest", "testpg/testdb", "explaintest",
		"githubtest", "testnats", "eventstoreimage/helper":
		return true
	default:
		return false
	}
}

func testHelper(path string) bool {
	for _, helper := range []string{"fixtureenv"} {
		if inPackage(path, envoy+helper) {
			return true
		}
	}
	return false
}

func rawBusMember(obj types.Object) string {
	if obj.Pkg() == nil || obj.Pkg().Path() != bus {
		return ""
	}
	name := obj.Name()
	if !rawMemberName(name) {
		return ""
	}
	client := obj.Pkg().Scope().Lookup("Client")
	if client == nil {
		return ""
	}
	member, _, _ := types.LookupFieldOrMethod(client.Type(), true, obj.Pkg(), name)
	if obj == member {
		return name
	}
	return ""
}

func rawMemberName(name string) bool {
	switch name {
	case "JS", "Connection", "Conn", "AddReconnectHook", "ConfirmMarkedBy":
		return true
	default:
		return false
	}
}

func fileAllowances(pass *analysis.Pass, doc *ast.CommentGroup) map[string]bool {
	if doc == nil {
		return nil
	}
	var allows map[string]bool
	for _, comment := range doc.List {
		if !strings.HasPrefix(comment.Text, "//envoyboundary:") {
			continue
		}
		args := strings.Fields(comment.Text)
		if len(args) != 4 || args[0] != "//envoyboundary:allow" || !validAllowance(args[1], args[2], args[3]) {
			pass.Reportf(comment.Pos(), "use //envoyboundary:allow <import|handle> <exact name> dispatch://INFRA-N")
			continue
		}
		key := args[1] + " " + args[2]
		if allows[key] {
			pass.Reportf(comment.Pos(), "duplicate Dispatch boundary allowance for %s", key)
			continue
		}
		if allows == nil {
			allows = make(map[string]bool)
		}
		allows[key] = true
	}
	return allows
}

func validAllowance(kind, name, rationale string) bool {
	for _, issue := range strings.Split(rationale, ",") {
		num, ok := strings.CutPrefix(issue, "dispatch://INFRA-")
		if !ok || num == "" || strings.Trim(num, "0123456789") != "" {
			return false
		}
	}
	switch kind {
	case "import":
		return strings.HasPrefix(name, internal) && !strings.ContainsAny(name, "*?[]$") && !allowsImport(name)
	case "handle":
		member, ok := strings.CutPrefix(name, "bus.Client.")
		return ok && rawMemberName(member)
	default:
		return false
	}
}
