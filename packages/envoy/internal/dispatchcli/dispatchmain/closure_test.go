package main

import (
	"debug/buildinfo"
	"debug/elf"
	"debug/gosym"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

const (
	envoyModule = "github.com/sjawhar/envoy"
	natsClient  = "github.com/nats-io/nats.go"
)

var deliveryPackages = []string{
	natsClient,
	envoyModule + "/envoyops",
	envoyModule + "/nativeclient",
	envoyModule + "/natsdial",
	envoyModule + "/natsconn",
	envoyModule + "/presence",
	envoyModule + "/publish",
	envoyModule + "/acprelay",
	envoyModule + "/agentsocket",
	envoyModule + "/envoybus",
	envoyModule + "/relaywire",
}

var serverPackages = []string{
	envoyModule + "/internal/dispatch",
	envoyModule + "/cmd/listener",
}

// TestDispatchLinksOnlyTheListedModules is finding answer F-clis-037's list and test: it builds
// dispatch as the release builds it, with CGO_ENABLED=0, and fails on each module it links that
// testdata/linked-modules.txt does not hold and on each listed module it does not link. It reads
// the modules of the build info when the binary carries them, and the packages of the function
// table always, since a Bazel build may carry no module list.
func TestDispatchLinksOnlyTheListedModules(t *testing.T) {
	listed := listedModules(t)
	binary := buildWithoutCgo(t, cmdtest.Command{Name: "dispatch"})
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range info.Deps {
		if !slices.Contains(listed, dep.Path) {
			t.Errorf("dispatch links the module %s, which testdata/linked-modules.txt does not hold", dep.Path)
		}
	}
	thirdParty := 0
	for _, pkg := range linkedPackages(t, binary) {
		first, _, _ := strings.Cut(pkg, "/")
		if !strings.Contains(first, ".") || strings.HasPrefix(pkg, "type:") || strings.HasPrefix(pkg, "go:") {
			continue
		}
		thirdParty++
		if !slices.ContainsFunc(listed, func(module string) bool { return linksPackage([]string{pkg}, module) }) {
			t.Errorf("dispatch links %s, of a module testdata/linked-modules.txt does not hold", pkg)
		}
	}
	if thirdParty == 0 {
		t.Fatal("dispatch links no package outside the standard library: UNKNOWN")
	}
	if len(info.Deps) == 0 {
		t.Log("dispatch carries no module list in its build info: the check reads its function table only")
		return
	}
	for _, module := range listed {
		if module != envoyModule && !slices.ContainsFunc(info.Deps, func(dep *debug.Module) bool { return dep.Path == module }) {
			t.Errorf("testdata/linked-modules.txt holds %s, which dispatch does not link", module)
		}
	}
}

// TestDispatchLinksNoDeliveryOrServerCode is finding answer F-clis-004 and c-types part (3): the
// function table of dispatch, built as the release builds it, and go list -deps of its package
// name no package of the Envoy delivery code (the NATS client, envoy's messaging operations, the
// native session library, the daemon's publisher, the ACP relay, a session's socket, Dispatch's
// access to the bus and the relay's wire), of Dispatch's server or of the listener. The control is
// a binary that calls nats.Connect, built the same way: the check must find nats.go in it.
func TestDispatchLinksNoDeliveryOrServerCode(t *testing.T) {
	control := linkedPackages(t, buildWithoutCgo(t, cmdtest.Command{Name: "natsprobe", Target: "./testdata/natsprobe"}))
	if !linksPackage(control, natsClient) {
		t.Fatalf("control: a binary that calls nats.Connect links no function of %s, so the check cannot see one", natsClient)
	}
	linked := linkedPackages(t, buildWithoutCgo(t, cmdtest.Command{Name: "dispatch"}))
	for _, want := range []string{envoyModule + "/dispatchclient", envoyModule + "/dispatchwire"} {
		if !linksPackage(linked, want) {
			t.Fatalf("dispatch links no function of %s: UNKNOWN", want)
		}
	}
	for _, denied := range slices.Concat(deliveryPackages, serverPackages) {
		if linksPackage(linked, denied) {
			t.Errorf("dispatch links %s", denied)
		}
	}
	deps := importPaths(goListDeps(t, "."))
	if !slices.Contains(deps, envoyModule+"/dispatchclient") {
		t.Fatalf("go list -deps lists %d packages and not %s/dispatchclient: UNKNOWN", len(deps), envoyModule)
	}
	for _, denied := range slices.Concat(deliveryPackages, serverPackages) {
		if linksPackage(deps, denied) {
			t.Errorf("go list -deps lists %s", denied)
		}
	}
}

func listedModules(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "linked-modules.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for line := range strings.SplitSeq(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			listed = append(listed, line)
		}
	}
	if !slices.Contains(listed, envoyModule) || len(listed) < 2 {
		t.Fatalf("testdata/linked-modules.txt lists %q, not %s and the modules it needs: UNKNOWN", listed, envoyModule)
	}
	return listed
}

func buildWithoutCgo(t *testing.T, command cmdtest.Command) string {
	t.Helper()
	if _, declared := os.LookupEnv("ENVOY_TEST_BINARIES"); !declared {
		command.Env = append(os.Environ(), "CGO_ENABLED=0")
	}
	binary := cmdtest.BuildCommand(t, command)
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatalf("read the build settings of %s: %v", binary, err)
	}
	cgo := "unset"
	for _, setting := range info.Settings {
		if setting.Key == "CGO_ENABLED" {
			cgo = setting.Value
		}
	}
	if cgo != "0" {
		t.Fatalf("%s was built with CGO_ENABLED %s, want 0, as the release builds it", binary, cgo)
	}
	return binary
}

func linkedPackages(t *testing.T, binary string) []string {
	t.Helper()
	file, err := elf.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	pcln, text := file.Section(".gopclntab"), file.Section(".text")
	if pcln == nil || text == nil {
		t.Fatalf("%s has no Go function table or text section", binary)
	}
	data, err := pcln.Data()
	if err != nil {
		t.Fatal(err)
	}
	table, err := gosym.NewTable(nil, gosym.NewLineTable(data, text.Addr))
	if err != nil {
		t.Fatalf("read Go function table from %s: %v", binary, err)
	}
	var packages []string
	for _, fn := range table.Funcs {
		packages = append(packages, strings.ReplaceAll(fn.PackageName(), "%2e", "."))
	}
	if !slices.Contains(packages, "main") {
		t.Fatalf("%s has no main package function: UNKNOWN", binary)
	}
	return packages
}

func linksPackage(packages []string, path string) bool {
	return slices.ContainsFunc(packages, func(pkg string) bool { return pkg == path || strings.HasPrefix(pkg, path+"/") })
}
