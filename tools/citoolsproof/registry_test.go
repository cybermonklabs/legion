//go:build citoolsproof_registry

package citoolsproof

import (
	"flag"
	"maps"
	"os"
	"strings"
	"testing"
	"time"
)

var regTestArguments []string

func init() {
	// The registry prerequisites arrive as the Go testing flags -base-helper, -base-ref and
	// -registry-binary; TestRegistryMatrix and TestRegistryRoundtrip read them, with any
	// positional arguments, through one strict argument reader (regParseArgs).
	for _, name := range []string{"base-helper", "base-ref", "registry-binary"} {
		flag.Func(name, "registry comparison prerequisite", func(value string) error {
			regTestArguments = append(regTestArguments, "--"+name, value)
			return nil
		})
	}
}

func TestRegistryMatrix(t *testing.T) {
	ctx := regTestContext(t, 20*time.Minute)
	args := append(append([]string(nil), regTestArguments...), flag.Args()...)
	options, err := regRegistryPrerequisites(ctx, regRepoRoot(t), args, os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	fixture := regNewFixture(t, ctx, options)
	for _, row := range regMatrixRows() {
		t.Run(row.regName, func(t *testing.T) {
			fixture.regSetPhase(row.regName, regFault{})
			t.Cleanup(func() { fixture.regSetPhase("between-rows", regFault{}) })
			regRunMatrixRow(t, fixture, row)
		})
	}
	fixture.regAudit(t, true)
}

func regRunMatrixRow(t *testing.T, fixture *regFixture, row regMatrixRow) {
	t.Helper()
	member := row.regKind == "fill-member" || row.regKind == "bad-member"
	name := strings.ToLower(strings.TrimPrefix(row.regName, "M-"))
	if row.regKind == "repair" {
		name = "repair"
	}
	target, data, title := fixture.regRow(t, name, member)
	rows := []regTool{target, fixture.regBootstrap}
	seed := func() {
		fixture.regSetPhase("seed-"+name, regFault{})
		fixture.regFilled(t, target)
		fixture.regSetPhase(row.regName, regFault{})
	}
	switch row.regKind {
	case "held", "repair", "missing", "bad-held", "integrity":
		seed()
		if row.regKind == "repair" || row.regKind == "bad-held" {
			fixture.regDelete(t, "/manifests/"+target.regTag())
		}
		if row.regKind == "missing" {
			fixture.regDelete(t, "/blobs/sha256:"+target.regString("digest"))
		}
		if row.regKind == "bad-held" {
			fixture.regCorrupt(t, target)
		}
		if row.regKind == "repair" {
			// Seed ORAS's own copy through the delivered copier, then make both
			// upstream assets unavailable. Repair must use the verified copy.
			copied := maps.Clone(fixture.regBootstrap)
			copied["second_source"], copied["mirror_from"], copied["mirror_member"] = "ghcr-mirror", copied["primary"], ""
			delete(copied, "second_url")
			delete(copied, "second_member")
			fixture.regSetPhase("seed-repair-oras", regFault{})
			code, output, _ := fixture.regCopier(t, []regTool{copied})
			if code != 0 || !strings.Contains(output, "filled "+copied.regString("name")+" ") {
				t.Fatalf("ORAS copy seed failed (exit %d): %s", code, output)
			}
			copied["primary"] = ""
			fixture.regFront.regAsset(target.regAssetPath(), nil)
			fixture.regFront.regAsset(fixture.regBootstrap.regAssetPath(), nil)
			t.Cleanup(func() { fixture.regFront.regAsset(fixture.regBootstrap.regAssetPath(), fixture.regArchive) })
			fixture.regSetPhase(row.regName, regFault{})
			code, output, records := fixture.regCopier(t, []regTool{target, copied})
			if err := regCheckOutcome(row, code, output, records); err != nil {
				t.Fatalf("%v: %s", err, output)
			}
			read := false
			for _, record := range records {
				if record.Method == "GET" && strings.HasSuffix(record.Path, "/blobs/sha256:"+target.regString("digest")) {
					read = true
				}
			}
			if !read || !strings.Contains(output, "ghcr-mirror served the bytes") {
				t.Fatal("repair did not read held bytes and prepare ORAS from its verified copy")
			}
			fixture.regConsumers(t, target, data, title)
			fixture.regDelete(t, "/manifests/"+copied.regTag())
			fixture.regDelete(t, "/blobs/sha256:"+copied.regString("digest"))
			return
		}
		if row.regKind == "integrity" {
			fixture.regConsumers(t, target, data, title)
			fixture.regCorrupt(t, target)
			fixture.regRefuseCorruptConsumers(t, target)
			return
		}
	case "cold", "bootstrap-cold":
		fixture.regFront.regAsset(target.regAssetPath(), nil)
		if row.regKind == "cold" {
			rows = []regTool{target}
		} else {
			held, _, _ := fixture.regRow(t, "bootstrap-held", false)
			fixture.regSetPhase("seed-bootstrap-held", regFault{})
			fixture.regFilled(t, held)
			cold := maps.Clone(fixture.regBootstrap)
			cold["second_source"], cold["mirror_from"], cold["mirror_member"] = "ghcr-mirror", cold["primary"], ""
			delete(cold, "second_url")
			delete(cold, "second_member")
			fixture.regFront.regAsset(fixture.regBootstrap.regAssetPath(), nil)
			t.Cleanup(func() { fixture.regFront.regAsset(fixture.regBootstrap.regAssetPath(), fixture.regArchive) })
			rows = []regTool{held, target, cold}
		}
	case "bad-source":
		fixture.regFront.regAsset(target.regAssetPath(), append(append([]byte(nil), data...), []byte("changed\n")...))
	case "bad-member":
		fixture.regFront.regAsset(target.regAssetPath(), regTar(t, "bin/probe", append(append([]byte(nil), data...), []byte("changed\n")...), 0755))
	case "none":
		rows = nil
		for _, source := range []string{"github-release", "npm", "pypi", "pulumi-releases", "helm-releases"} {
			none, _, _ := fixture.regRow(t, "none-"+source, false)
			none["second_source"], none["second_url"], none["second_member"] = source, none["primary"], ""
			delete(none, "mirror_from")
			delete(none, "mirror_member")
			if source == "npm" {
				none["npm_package"], none["npm_member"] = "@example/probe", "package/probe"
				delete(none, "second_url")
				delete(none, "second_member")
			}
			rows = append(rows, none)
		}
		rows = append(rows, fixture.regBootstrap)
	}
	fault := row.regFault
	if row.regKind == "readback" {
		fault.regDeleteAfter = "/v2/" + fixture.regFront.regPackage + "/manifests/" + target.regTag()
	}
	fixture.regSetPhase(row.regName, fault)
	code, output, records := fixture.regCopier(t, rows)
	if err := regCheckOutcome(row, code, output, records); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if row.regKind == "held" || strings.HasPrefix(row.regKind, "fill-") || row.regKind == "cold" || row.regKind == "bootstrap-cold" {
		if !strings.Contains(output, map[string]string{"held": "held ", "fill-whole": "filled ", "fill-member": "filled ", "cold": "cold ", "bootstrap-cold": "cold "}[row.regKind]+target.regString("name")+" ") {
			t.Fatal("copier did not report this row's outcome")
		}
	}
	switch row.regKind {
	case "fill-whole", "fill-member":
		postFill := false
		for _, record := range records {
			if record.Method == "HEAD" && strings.HasSuffix(record.Path, "/blobs/sha256:"+target.regString("digest")) && record.Status == 200 {
				postFill = true
			}
		}
		if !postFill {
			t.Fatal("no successful post-fill HEAD")
		}
		fixture.regConsumers(t, target, data, title)
	case "cold", "bootstrap-cold":
		if !strings.Contains(output, "::warning::") {
			t.Fatal("cold row emitted no warning")
		}
		if row.regKind == "bootstrap-cold" && (!strings.Contains(output, "held bootstrap-held ") || !strings.Contains(output, "cold "+fixture.regBootstrap.regString("name")+" ") || strings.Contains(output, "served the bytes")) {
			t.Fatal("cold run prepared ORAS or lost the held row")
		}
	case "state":
		injected := false
		for _, record := range records {
			if record.Method == row.regFault.regMethod && strings.Contains(record.Path, row.regFault.regPath) {
				injected = record.Status == row.regFault.regStatus
			}
		}
		if !injected {
			t.Fatal("state row's deliberate fault was not exercised")
		}
	case "upload", "location", "manifest":
		attempted := false
		for _, record := range records {
			if record.Method == row.regFault.regMethod && strings.Contains(record.Path, row.regFault.regPath) {
				attempted = true
			}
		}
		if !attempted {
			t.Fatal("upload fault was not exercised")
		}
		if strings.Contains(output, "filled "+target.regString("name")+" ") {
			t.Fatal("refused upload claimed a fill")
		}
		if row.regKind == "manifest" {
			fixture.regSetPhase("M-upload-manifest-repair", regFault{})
			fixture.regFront.regAsset(target.regAssetPath(), nil)
			repaired, repairOutput, repairRecords := fixture.regCopier(t, rows)
			if repaired != 0 || !strings.Contains(repairOutput, "held "+target.regString("name")+" ") || !regNoSource(repairRecords, target.regAssetPath()) {
				t.Fatalf("partial upload repair depended on upstream or failed (exit %d): %s", repaired, repairOutput)
			}
			fixture.regConsumers(t, target, data, title)
		}
	case "readback":
		deleted := false
		for _, record := range records {
			if record.Source == "owned-fault" && record.Method == "DELETE" && record.Status == 202 {
				deleted = true
			}
		}
		if !deleted || strings.Contains(output, "filled "+target.regString("name")+" ") {
			t.Fatal("post-fill absence did not refuse")
		}
	case "none":
		for _, none := range rows {
			if !strings.Contains(output, "none "+none.regString("name")+" needs no copy") {
				t.Fatal("non-OCI row was not reported")
			}
		}
		for _, record := range records {
			if strings.HasPrefix(record.Path, "/v2/") {
				t.Fatal("non-copy row accessed registry storage")
			}
		}
	}
}

func TestRegistryRoundtrip(t *testing.T) {
	ctx := regTestContext(t, 15*time.Minute)
	args := append(append([]string(nil), regTestArguments...), flag.Args()...)
	options, err := regRoundtripPrerequisites(args, os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	fixture := regObserverFixture(t, ctx, options)
	manifest, probe := fixture.regProbeManifest(t)
	fixture.regObserveProbe(t, manifest, probe)
}
