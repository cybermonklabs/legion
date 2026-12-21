#!/usr/bin/env python3
"""Build and consume credential-free, hashed native Cipher role proof inputs."""

import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile

FORMAT = "cipher-role-process-build/1"
PACKAGE = "github.com/sjawhar/envoy/cmd/cipherd"
PROPERTIES = {
    "bootstrap": ["bootstrap-refusals", "fixed-role-validation", "prepared-migrate", "storetest-bootstrap", "fresh-bootstrap-smoke", "dev-launcher", "history-repair", "mark-composition", "census-placement"],
    "processes": ["compatible-operations", "migration-identity", "future-objects", "exact-catalog", "activation-order", "restricted-operations", "command-authority", "audit-boundary", "guard-before-listen", "authority-matrix", "catalog-matrix", "dev-launcher"],
    "capture": ["catalog-capture"],
}
TESTS = {
    "bootstrap": "TestCipherMigrationBootstrapProcesses",
    "processes": "TestCipherRoleProcessesPreserveOperations",
    "capture": "TestCipherRoleCatalogCapture",
}
CONTROLS = {
    "absent-role-skip": ("bootstrap", ["bootstrap-refusals"]),
    "accept-unsafe-role": ("bootstrap", ["fixed-role-validation", "storetest-bootstrap"]),
    "remove-production-census": ("bootstrap", ["census-placement"]),
    "remove-old-identity-decl": ("bootstrap", ["history-repair"]),
    "remove-forward-repair": ("bootstrap", ["history-repair"]),
    "stale-premark-snapshot": ("bootstrap", ["mark-composition"]),
    "broad-type-sweep": ("bootstrap", ["mark-composition"]),
    "guard-bypass-owner": ("processes", ["guard-before-listen", "audit-boundary", "command-authority", "authority-matrix"]),
    "migration-login-owner": ("processes", ["migration-identity", "future-objects", "exact-catalog", "dev-launcher"]),
    "remove-old-login-grants": ("processes", ["compatible-operations", "exact-catalog"]),
    "excess-table-grants": ("processes", ["exact-catalog", "future-objects"]),
}
BUILD_COMMANDS = []
COMPANIONS = {"agent-secrets": "cipher", "agent-secrets-helper": "cipher-helper", "agent-secrets-devrelay": "cipher-devrelay",
              "dev-oidc-issuer": "dev-oidc-issuer", "dev-airlock-stands": "dev-proxy-stands"}


def fail(message):
    raise ValueError(message)


def sha(path):
    h = hashlib.sha256()
    with path.open("rb") as source:
        for block in iter(lambda: source.read(1024 * 1024), b""):
            h.update(block)
    return h.hexdigest()


def json_read(path):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                fail("duplicate JSON key " + key)
            result[key] = value
        return result
    return json.loads(path.read_text(), object_pairs_hook=unique)


def json_write(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("x") as dest:
        json.dump(value, dest, sort_keys=True, indent=2)
        dest.write("\n")
        dest.flush()
        os.fsync(dest.fileno())


def absolute(value):
    path = Path(value)
    if not path.is_absolute():
        raise argparse.ArgumentTypeError("paths must be absolute")
    return path.resolve()


def fresh(path):
    if path.exists() and any(path.iterdir()):
        fail("output directory must be absent or empty: " + str(path))
    path.mkdir(parents=True, exist_ok=True)


def clean_env():
    # No inherited application or cloud credentials enter builds or scenarios.
    keep = ("PATH", "HOME", "TMPDIR", "GOTMPDIR", "GOCACHE", "GOMODCACHE", "GOPATH", "GOTOOLCHAIN", "GOROOT", "SSL_CERT_FILE", "SSL_CERT_DIR", "LANG", "LC_ALL")
    return {key: os.environ[key] for key in keep if key in os.environ} | {"CGO_ENABLED": "0", "GOWORK": "off", "GOMAXPROCS": "2", "PYTHONDONTWRITEBYTECODE": "1"}


def command(argv, cwd, env=None):
    BUILD_COMMANDS.append({"argv": [str(x) for x in argv], "cwd": str(cwd), "environment": {"CGO_ENABLED": "0", "GOWORK": "off"}})
    result = subprocess.run([str(x) for x in argv], cwd=cwd, env=env or clean_env(), stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if result.returncode:
        # Build commands have no secrets; runtime command output is never copied
        # here. The Go driver writes only explicit safe observations.
        sys.stderr.buffer.write(result.stderr)
        fail("command failed (not a caught control): " + " ".join(str(x) for x in argv))
    return result.stdout


def input_file(name):
    value = os.environ.get(name, "")
    if not value or not Path(value).is_absolute() or not Path(value).is_file():
        fail(name + " must name an absolute staged input file")
    return Path(value).resolve()


def compatible(args, out, staged=None):
    if not re.fullmatch(r"[^\s@]+@sha256:[0-9a-f]{64}", args.compatible_image or ""):
        fail("compatible provenance requires an immutable repository@sha256 digest")
    if staged is None:
        staged = (input_file("CIPHER_ROLES_COMPATIBLE_BINARY"), input_file("CIPHER_ROLES_COMPATIBLE_EXTRACTION"), input_file("CIPHER_ROLES_COMPATIBLE_IMAGE_INSPECT"))
    binary, extraction_path, inspect_path = staged
    extraction, inspected = json_read(extraction_path), json_read(inspect_path)
    if not isinstance(inspected, list) or len(inspected) != 1:
        fail("compatible image inspect must be the one-element docker image inspect JSON")
    image = inspected[0]
    revision = image.get("Config", {}).get("Labels", {}).get("org.opencontainers.image.revision", "")
    platform = command(["go", "env", "GOOS", "GOARCH"], args.source_root).decode().splitlines()
    platform = "/".join(platform)
    if not re.fullmatch(r"[0-9a-f]{40}", revision) or args.compatible_image not in image.get("RepoDigests", []):
        fail("immutable compatible digest or independently read OCI source revision is missing")
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", image.get("Id", "")):
        fail("compatible image configuration digest is missing")
    if platform != image.get("Os", "") + "/" + image.get("Architecture", ""):
        fail("compatible binary platform differs from the native build platform")
    required = {"format": "cipher-role-image-extraction/1", "image": args.compatible_image, "source_commit": revision,
                "platform": platform, "image_binary_path": "/usr/local/bin/envoy-broker", "binary_sha256": sha(binary), "image_config_digest": image["Id"]}
    if set(extraction) != set(required) | {"authorized_ci_run"} or any(extraction.get(key) != value for key, value in required.items()):
        fail("compatible extraction record has missing/unknown fields or disagrees with binary bytes and independent image provenance")
    if not re.fullmatch(r"https://github\.com/cybermonklabs/legion/actions/runs/[0-9]+", extraction.get("authorized_ci_run", "")):
        fail("compatible extraction record requires the public source repository's authorized CI run URL")
    info = command(["go", "version", "-m", binary], args.source_root).decode()
    stamps = re.findall(r"(?:vcs\.revision=|main\.buildCommit=)([0-9a-f]{40})", info)
    if not stamps or any(stamp != revision for stamp in stamps):
        fail("compatible binary's real Go build provenance disagrees with its OCI revision")
    if "vcs.modified=true" in info:
        fail("compatible release binary records a modified source tree")
    if out is None:
        return required | {"authorized_ci_run": extraction["authorized_ci_run"]}
    directory = out / "compatible"
    directory.mkdir()
    shutil.copy2(binary, directory / "broker")
    (directory / "broker").chmod(0o755)
    shutil.copyfile(extraction_path, directory / "extraction.json")
    # Docker's full inspection may include unrelated environment values or
    # registry aliases. Retain only independently read public provenance.
    inspected_public = [{"Id": image["Id"], "RepoDigests": [args.compatible_image], "Os": image["Os"], "Architecture": image["Architecture"],
                         "Config": {"Labels": {"org.opencontainers.image.revision": revision}}}]
    json_write(directory / "image-inspect.json", inspected_public)
    settings = {}
    for line in info.splitlines():
        fields = line.strip().split("\t", 1)
        if len(fields) == 2 and fields[0] == "build":
            key, _, value = fields[1].partition("=")
            if key in ("-buildmode", "-compiler", "-trimpath", "CGO_ENABLED", "GOOS", "GOARCH", "vcs.revision", "vcs.modified"):
                settings[key] = value
    json_write(directory / "go-build-info.json", {"settings": settings, "source_stamps": stamps, "full_build_info_sha256": hashlib.sha256(info.encode()).hexdigest()})
    return required | {"broker": "compatible/broker", "authorized_ci_run": extraction["authorized_ci_run"], "image_inspect_input_sha256": sha(inspect_path)}


def source_files(root):
    result = {}
    for path in sorted(root.rglob("*")):
        if path.is_symlink():
            result[path.relative_to(root).as_posix()] = {"symlink": os.readlink(path)}
        elif path.is_file():
            result[path.relative_to(root).as_posix()] = {"sha256": sha(path), "executable": bool(path.stat().st_mode & 0o111)}
    return result


def broker_build(source, output, head):
    output.parent.mkdir(parents=True, exist_ok=True)
    flags = ["-buildvcs=false", "-trimpath", "-ldflags", "-X main.buildCommit=" + head]
    command(["go", "build", *flags, "-o", output, "./cmd/cipherd"], source / "packages/envoy")
    return {"broker": output, "flags": ["CGO_ENABLED=0", "GOWORK=off", *flags]}


def policy_output(broker, path):
    data = command([broker, "database-rights"], broker.parent, {"PATH": os.environ["PATH"]})
    policy = json.loads(data)
    if policy.get("format") != "cipher-database-rights/1" or not re.fullmatch(r"[0-9a-f]{64}", policy.get("migration_set_digest", "")):
        fail("binary emitted an invalid database-rights contract")
    if data != (json.dumps(policy, ensure_ascii=False, sort_keys=True, separators=(",", ":")) + "\n").encode():
        fail("database-rights did not emit canonical bytes")
    path.write_bytes(data)
    return policy


def fixture_variant(base_source, output, head, variant, fixture):
    source = output / "source"
    shutil.copytree(base_source, source, symlinks=True)
    module = source / "packages/envoy"
    store = module / "internal/cipher/store"
    extras = json_read(fixture / "future-objects.json")
    policy = json_read(store / "roles_policy.json")
    policy["objects"].extend(extras["first"])
    migrations = store / "migrations"
    (migrations / "20990101000000_role_proof_first.up.sql").write_bytes((fixture / "first.up.sql").read_bytes())
    (migrations / "20990101000001_role_proof_index.up.sql").write_bytes((fixture / "first-index.up.sql").read_bytes())
    if variant == "next":
        policy["objects"].extend(extras["next"])
    policy["objects"].sort(key=lambda obj: (obj["name"], obj["kind"], obj.get("arguments", "")))
    (store / "roles_policy.json").write_text(json.dumps(policy, sort_keys=True, indent=2) + "\n")
    if variant == "next":
        # Render the cumulative delta from the real writer in this private copy.
        # The frozen shipped timestamp migration is never regenerated or edited.
        render = "import roles_generate; print(roles_generate.migration_sql(),end='')"
        rendered = command(["python3", "-B", "-c", render], store)
        (migrations / "20990101000002_role_proof_next.up.sql").write_bytes((fixture / "next.up.sql").read_bytes() + rendered)
    result = broker_build(source, output / "broker", head)
    inventory = policy_output(result["broker"], output / "rights.json")
    return {"source": source, "broker": result["broker"], "flags": result["flags"], "inventory": output / "rights.json", "migration_set_digest": inventory["migration_set_digest"]}


MARK = "20261208140615_audit_marks.up.sql"
MARK_SHA256 = "b904143a1ddcd12899ac282ce150a5adf513a1a8653157da8bd93e29ee3eb516"
INITIAL = "20261208034000_database_rights.up.sql"
HISTORY_PINS = {
    INITIAL: ("d9ec2745424ca5b2ebe2a9067fbbdc9e0087cfd1", "a874aa41e0556f770d2e2abc71a29d5e9454bf8a79d2813005977d7685c7a62a"),
    "20261206180444_audit_expansion.up.sql": ("7d65556d54c561abb6aa53b3b7cfc057e2377127", "ec042acb7a9dbcf7eeebb99f28dc09ef27f0fc96533017e826bb5916dfa49531"),
    "20261206180445_audit_at_id.up.sql": ("7d65556d54c561abb6aa53b3b7cfc057e2377127", "0ee62637fda6818d2bc1b35de672da07133f642e080906ee9db9f04c227403f0"),
    "20261206180446_audit_generation_xact.up.sql": ("7d65556d54c561abb6aa53b3b7cfc057e2377127", "1bdf1b87efddd4b6a3e44146e9208ff8402d327a113e62e3aa30f5ab0d4e0f7a"),
    "20261206180447_audit_generation_legacy.up.sql": ("7d65556d54c561abb6aa53b3b7cfc057e2377127", "5bd26a5d81d1f77fc06f058eb5c545316e41ab7a626b5251302101d09d1c5555"),
    "20261206230535_audit_projection_spans.up.sql": ("7d65556d54c561abb6aa53b3b7cfc057e2377127", "b0d4edef46cfe58bd17b644218b2fe77dd97ad937813790e570991f4035707ba"),
}


def built_variant(source, output, head):
    built = broker_build(source, output / "broker", head)
    inventory = policy_output(built["broker"], output / "rights.json")
    return {"source": source, "broker": built["broker"], "flags": built["flags"],
            "inventory": output / "rights.json", "migration_set_digest": inventory["migration_set_digest"]}


def mark_variant(base_source, output, head, placement, fixture):
    source = output / "source"
    shutil.copytree(base_source, source, symlinks=True)
    store = source / "packages/envoy/internal/cipher/store"
    migrations = store / "migrations"
    mark = fixture / MARK
    if sha(mark) != MARK_SHA256:
        fail("pinned audit_marks creation bytes differ from cfe4c6eb017d5d65fdfb71cceb5397f320abba32")
    originals = {path.name: sha(path) for path in migrations.glob("*")}
    shutil.copyfile(mark, migrations / MARK)
    policy = json_read(store / "roles_policy.json")
    if any(obj["name"] == "audit_marks" for obj in policy["objects"]):
        fail("H must retain the pre-mark policy")
    policy["objects"].append({"name": "audit_marks", "kind": "table", "serving": ["SELECT", "INSERT", "DELETE"],
                              "source": "test-built mark composition; not shipped H"})
    policy["objects"].sort(key=lambda obj: (obj["name"], obj["kind"], obj.get("arguments", "")))
    (store / "roles_policy.json").write_text(json.dumps(policy, sort_keys=True, indent=2) + "\n")
    identity = "20261211084613" if placement == "before" else "20261211084615"
    identity += "_audit_marks_rights_synth.up.sql"
    command(["python3", "-B", "roles_generate.py", "--write-migration", "--objects", "audit_marks", "--migration-name", identity], store)
    if any(sha(migrations / name) != checksum for name, checksum in originals.items()) or sha(migrations / MARK) != MARK_SHA256:
        fail("mark candidate changed a production H identity or pinned creation text")
    json_write(output / "overlay.json", {"candidate": "C-" + placement, "base": head, "mark_source": "cfe4c6eb017d5d65fdfb71cceb5397f320abba32",
                                        "mark_sha256": MARK_SHA256, "synthetic_grant": identity, "production_migrations": originals})
    return built_variant(source, output, head)


def census_variant(base_source, output, head, shape):
    source = output / "source"
    shutil.copytree(base_source, source, symlinks=True)
    store = source / "packages/envoy/internal/cipher/store"
    migrations = store / "migrations"
    index = "-- pgmigrate:non-transactional\nCREATE INDEX CONCURRENTLY IF NOT EXISTS role_proof_window_index ON public.audit(id);\n"
    if shape == "prefix":
        (migrations / "20990201000000_role_proof_prefix.up.sql").write_text("ALTER TABLE public.audit ADD COLUMN role_proof_prefix integer;\n")
        (migrations / "20990201000001_role_proof_unsafe.up.sql").write_text("CREATE TABLE public.role_proof_unlisted(id integer);\n")
    (migrations / "20990202000000_role_proof_window.up.sql").write_text(index)
    if shape == "window-next":
        (migrations / "20990202000001_role_proof_after_window.up.sql").write_text("ALTER TABLE public.audit ADD COLUMN role_proof_after_window integer;\n")
    if shape == "terminal":
        policy = json_read(store / "roles_policy.json")
        policy["objects"].append({"name": "role_proof_required", "kind": "table", "serving": [], "source": "test-built missing final expected-set root"})
        (store / "roles_policy.json").write_text(json.dumps(policy, sort_keys=True, indent=2) + "\n")
    return built_variant(source, output, head)


def history_build(base_source, output, head, fixture):
    """A separate, source-retained historical producer uses the real runner.

    Only this test-built executable can select the immutable setup sets. Neither
    H's command nor any serving executable accepts an injected migration path.
    """
    source = output / "source"
    shutil.copytree(base_source, source, symlinks=True)
    module = source / "packages/envoy"
    store = module / "internal/cipher/store"
    numbered = {p.name: p.read_bytes() for p in (store / "migrations").glob("*.up.sql") if re.match(r"^[0-9]{4}_", p.name)}
    old = {}
    for name, (_, checksum) in HISTORY_PINS.items():
        path = store / "testdata/rights_history" / name
        if sha(path) != checksum:
            fail("immutable historical setup checksum differs: " + name)
        old[name] = path.read_bytes()
    expansion = {name: data for name, data in old.items() if name != INITIAL}
    mark = (fixture / MARK).read_bytes()
    if hashlib.sha256(mark).hexdigest() != MARK_SHA256:
        fail("historical mark bytes differ")
    sets = {
        "numbered": numbered,
        "initial": numbered | {INITIAL: old[INITIAL]},
        "expansion": numbered | expansion,
        "deficient": numbered | old,
        "marks": numbered | expansion | {MARK: mark},
        "recorded-marks": numbered | old | {MARK: mark},
    }
    for label, files in sets.items():
        directory = store / "role_proof_history_sets" / label / "migrations"
        directory.mkdir(parents=True)
        for name, data in files.items():
            (directory / name).write_bytes(data)
    (store / "role_proof_history.go").write_text('''package store

import (
    "context"
    "embed"
    "fmt"
    "io/fs"
)

//go:embed role_proof_history_sets/*/migrations/*.up.sql
var roleProofHistorySets embed.FS

// RoleProofHistory is present only in the retained historical setup build.
func RoleProofHistory(ctx context.Context, raw, shape string) error {
    switch shape {
    case "numbered", "initial", "expansion", "deficient", "marks", "recorded-marks":
    default:
        return fmt.Errorf("unknown immutable history shape")
    }
    files, err := fs.Sub(roleProofHistorySets, "role_proof_history_sets/"+shape)
    if err != nil { return err }
    s, err := Open(ctx, raw, migrationStartupRole("cipher_migrate"))
    if err != nil { return err }
    defer s.Close()
    return s.migrate(ctx, files, nil)
}
''')
    main = module / "cmd/role-history/main.go"
    main.parent.mkdir()
    main.write_text('''package main

import (
    "context"
    "fmt"
    "os"
    "github.com/sjawhar/envoy/internal/cipher/store"
)

var buildCommit string

func main() {
    if len(os.Args)!=2 || buildCommit=="" || buildCommit!=os.Getenv("CIPHER_ROLE_HEAD") { os.Exit(2) }
    if err:=store.RoleProofHistory(context.Background(),os.Getenv("BROKER_DATABASE_URL"),os.Args[1]);err!=nil {
        fmt.Fprintln(os.Stderr,err)
        os.Exit(1)
    }
    fmt.Println("migrate: all migrations applied")
}
''')
    broker = output / "history"
    flags = ["-buildvcs=false", "-trimpath", "-ldflags", "-X main.buildCommit=" + head]
    command(["go", "build", *flags, "-o", broker, "./cmd/role-history"], module)
    json_write(output / "history-sources.json", {"head": head, "pins": HISTORY_PINS, "mark_source": "cfe4c6eb017d5d65fdfb71cceb5397f320abba32",
                                               "mark_sha256": MARK_SHA256, "sets": {name: {file: hashlib.sha256(data).hexdigest() for file, data in files.items()} for name, files in sets.items()}})
    return {"source": source, "broker": broker, "flags": flags, "manifest": output / "history-sources.json"}


def bootstrap_build(source, directory, head):
    probe = directory / "bootstrap-source"
    probe.mkdir()
    module = source / "packages/envoy"
    match = re.search(r"(?m)^go ([0-9.]+)$", (module / "go.mod").read_text())
    if not match:
        fail("selected source has no exact Go version")
    name = "github.com/sjawhar/envoy/rolebootstrap"
    (probe / "go.mod").write_text(f"module {name}\n\ngo {match[1]}\n\nrequire github.com/sjawhar/envoy v0.0.0\nreplace github.com/sjawhar/envoy => {json.dumps(str(module))}\n")
    shutil.copyfile(module / "scripts/testdata/database-roles-storetest/bootstrap_test.go", probe / "bootstrap_test.go")
    output = directory / "storetest.test"
    command(["go", "test", "-c", "-mod=mod", "-buildvcs=false", "-trimpath", "-ldflags", f"-X {name}.buildCommit={head}", "-o", output, "."], probe)
    return output


def declaration(path):
    result = {"mode": "", "must_fail": [], "must_pass": []}
    for line in path.read_text().splitlines():
        for prefix, key in (("# check: ", "mode"), ("# must fail: ", "must_fail"), ("# must pass: ", "must_pass")):
            if line.startswith(prefix):
                value = line[len(prefix):]
                if key == "mode":
                    if result[key]:
                        fail("duplicate check header")
                    result[key] = value
                else:
                    result[key].append(value)
    return result


def relative_values(value, out):
    if isinstance(value, Path):
        return value.relative_to(out).as_posix()
    if isinstance(value, dict):
        return {key: relative_values(item, out) for key, item in value.items()}
    if isinstance(value, list):
        return [relative_values(item, out) for item in value]
    return value


def build(args):
    fresh(args.out)
    if not re.fullmatch(r"[0-9a-f]{40}", args.head):
        fail("--head must be the complete pushed source SHA")
    if args.build_mode == "all" and not re.fullmatch(r"[^\s@]+@sha256:[0-9a-f]{64}", args.compatible_image or ""):
        fail("--mode all requires --compatible-image with an immutable repository@sha256 digest")
    if args.build_mode == "bootstrap" and args.compatible_image:
        fail("--mode bootstrap accepts no compatible image; use --mode all for released-image proof")
    actual = command(["git", "rev-parse", "HEAD"], args.source_root).decode().strip()
    if actual != args.head or command(["git", "status", "--porcelain", "--untracked-files=all"], args.source_root):
        fail("source checkout must be clean at the exact --head SHA")
    manifest = {"format": FORMAT, "mode": args.build_mode, "head": actual, "git_tree": command(["git", "rev-parse", "HEAD^{tree}"], args.source_root).decode().strip(),
                "compatible": compatible(args, args.out) if args.build_mode == "all" else None, "targets": {}, "controls": []}
    source = args.out / "head/source"
    source.mkdir(parents=True)
    archive = command(["git", "archive", args.head, "packages/envoy"], args.source_root)
    with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
        tar.extractall(source, filter="data")
    fixture = source / "packages/envoy/cmd/cipherd/testdata/database-roles"
    manifest["go_version"] = command(["go", "version"], source / "packages/envoy").decode().strip()
    # Each retained control has an actual diff and a complete literal declaration.
    patches = {p.stem: p for p in (fixture / "mutants").glob("*.patch")}
    if set(patches) != set(CONTROLS):
        fail("required role-control patch inventory differs from retained source")
    target_sources = [("head", source, args.out / "head")]
    for label, (mode, failures) in CONTROLS.items():
        patch = patches[label]
        declared = declaration(patch)
        if declared["mode"] != mode or declared["must_fail"] != failures or not declared["must_pass"]:
            fail("incomplete causal declaration for " + label)
        required = declared["must_fail"] + declared["must_pass"]
        if len(required) != len(set(required)) or set(required) != set(PROPERTIES[mode]):
            fail("control must declare every property of its mode exactly once: " + label)
        if args.build_mode == "bootstrap" and mode != "bootstrap":
            continue
        directory = args.out / "controls" / label
        tree = directory / "source"
        shutil.copytree(source, tree, symlinks=True)
        # all:migrations embeds patch backups too; they would invalidate the set
        # before its causal mutation runs. Stale context must fail the build.
        command(["patch", "-p1", "--batch", "--forward", "--no-backup-if-mismatch", "--fuzz=0", "-i", patch], tree)
        target_sources.append((label, tree, directory))
        manifest["controls"].append({"label": label, **declared, "patch_sha256": sha(patch)})
    for label, tree, directory in target_sources:
        built = broker_build(tree, directory / "broker", args.head)
        inventory = policy_output(built["broker"], directory / "rights.json")
        target = {"source": tree, "head": actual, "broker": built["broker"], "flags": built["flags"], "inventory": directory / "rights.json", "migration_set_digest": inventory["migration_set_digest"]}
        mode = CONTROLS[label][0] if label != "head" else "both"
        if mode in ("bootstrap", "both"):
            target["bootstrap"] = bootstrap_build(tree, directory, args.head)
            if label == "head" or label in ("stale-premark-snapshot", "broad-type-sweep"):
                target["c_before"] = mark_variant(tree, directory / "C-before", args.head, "before", fixture)
                target["c_after"] = mark_variant(tree, directory / "C-after", args.head, "after", fixture)
            else:
                target["c_before"] = manifest["targets"]["head"]["c_before"]
                target["c_after"] = manifest["targets"]["head"]["c_after"]
            if label in ("head", "remove-production-census"):
                target["census"] = {shape: census_variant(tree, directory / ("census-" + shape), args.head, shape)
                                    for shape in ("prefix", "window", "window-next", "terminal")}
            else:
                target["census"] = manifest["targets"]["head"]["census"]
        if args.build_mode == "all" and mode in ("processes", "both"):
            target["first"] = fixture_variant(tree, directory / "first", args.head, "first", fixture)
            target["next"] = fixture_variant(tree, directory / "next", args.head, "next", fixture)
        manifest["targets"][label] = target
    manifest["history"] = history_build(source, args.out / "history", args.head, fixture)
    module = source / "packages/envoy"
    manifest["companions"] = {}
    for name, target in COMPANIONS.items():
        path = args.out / "companions" / name
        path.parent.mkdir(exist_ok=True)
        command(["go", "build", "-buildvcs=false", "-trimpath", "-o", path, "./cmd/" + target], module)
        manifest["companions"][name] = path
    driver = args.out / "driver/cipherd.test"
    driver.parent.mkdir()
    # A command's test package can be linked under its import path rather than
    # executable package main. Stamp both spellings; the driver checks its
    # actual variable before accepting any artifact or opening a database.
    driver_stamp = f"-X main.buildCommit={args.head} -X {PACKAGE}.buildCommit={args.head}"
    driver_flags = ["-tags", "multiprocess,databaseroles", "-buildvcs=false", "-trimpath", "-ldflags", driver_stamp]
    command(["go", "test", "-c", *driver_flags, "-o", driver, "./cmd/cipherd"], module)
    manifest["driver"] = {"path": driver, "flags": driver_flags, "head": actual}
    manifest["build_commands"] = BUILD_COMMANDS
    manifest = relative_values(manifest, args.out)
    manifest["files"] = source_files(args.out)
    json_write(args.out / "manifest.json", manifest)
    (args.out / "manifest.sha256").write_text(sha(args.out / "manifest.json") + "\n")
    print("CIPHER_ROLE_BINARIES=" + str(args.out))


def verify(root, requested_mode):
    manifest = json_read(root / "manifest.json")
    required = {"format", "mode", "head", "git_tree", "compatible", "targets", "controls", "driver", "companions", "files", "build_commands", "go_version", "history"}
    if not isinstance(manifest, dict) or not required <= manifest.keys():
        fail("required build identity metadata is missing")
    if manifest["mode"] not in ("bootstrap", "all") or requested_mode not in TESTS:
        fail("unsupported build or scenario mode")
    if requested_mode == "processes" and manifest["mode"] != "all":
        fail("processes requires an all-mode manifest with the verified released compatible image")
    if manifest["mode"] == "bootstrap" and manifest["compatible"] is not None:
        fail("bootstrap-only manifest must not claim released-image provenance")
    expected_controls = {name: value for name, value in CONTROLS.items() if manifest["mode"] == "all" or value[0] == "bootstrap"}
    if not re.fullmatch(r"[0-9a-f]{40}", manifest["head"]) or not re.fullmatch(r"[0-9a-f]{40}", manifest["git_tree"]) or not manifest["build_commands"] or not manifest["go_version"]:
        fail("source/toolchain/build-command identity metadata is incomplete")
    if manifest["driver"]["head"] != manifest["head"] or not manifest["driver"]["flags"] or set(manifest["companions"]) != set(COMPANIONS):
        fail("driver identity/flags or companion inventory is incomplete")
    controls = {entry["label"]: entry for entry in manifest["controls"]}
    if len(controls) != len(manifest["controls"]) or set(controls) != set(expected_controls) or set(manifest["targets"]) != {"head"} | set(expected_controls):
        fail("required head/control artifact inventory is missing or duplicated")
    for label, (mode, failures) in expected_controls.items():
        declaration = controls[label]
        properties = declaration["must_fail"] + declaration["must_pass"]
        if declaration["mode"] != mode or declaration["must_fail"] != failures or len(properties) != len(set(properties)) or set(properties) != set(PROPERTIES[mode]):
            fail("consumed causal declaration differs from its complete property inventory: " + label)
    def checked_path(name):
        if not isinstance(name, str) or not name or Path(name).is_absolute() or ".." in Path(name).parts:
            fail("artifact path is not relative to its root")
        path = root / name
        if not path.resolve().is_relative_to(root):
            fail("artifact path resolves outside its root")
        return path
    def required_file(name):
        checked_path(name)
        if not re.fullmatch(r"[0-9a-f]{64}", manifest["files"].get(name, {}).get("sha256", "")):
            fail("required artifact has no recorded byte hash: " + name)
    required_file(manifest["driver"]["path"])
    if manifest["mode"] == "all":
        if not isinstance(manifest["compatible"], dict):
            fail("all-mode manifest requires released compatible-image provenance")
        required_file(manifest["compatible"]["broker"])
        for name in ("compatible/extraction.json", "compatible/image-inspect.json", "compatible/go-build-info.json"):
            required_file(name)
    required_file(manifest["history"]["broker"])
    required_file(manifest["history"]["manifest"])
    for name in manifest["companions"].values():
        required_file(name)
    if manifest.get("format") != FORMAT or (root / "manifest.sha256").read_text().strip() != sha(root / "manifest.json"):
        fail("build manifest identity mismatch")
    for name, record in manifest["files"].items():
        path = root / name
        if Path(name).is_absolute() or ".." in Path(name).parts:
            fail("artifact manifest path escapes its root")
        if "symlink" in record:
            if not path.is_symlink() or os.readlink(path) != record["symlink"]:
                fail("retained source symbolic link mismatch: " + name)
        elif not path.is_file() or path.is_symlink() or sha(path) != record["sha256"] or bool(path.stat().st_mode & 0o111) != record["executable"]:
            fail("staged artifact bytes or executable mode mismatch: " + name)
    if manifest["mode"] == "all":
        actual_compatible = compatible(argparse.Namespace(source_root=root, compatible_image=manifest["compatible"]["image"]), None,
                                       (checked_path(manifest["compatible"]["broker"]), checked_path("compatible/extraction.json"), checked_path("compatible/image-inspect.json")))
        if any(manifest["compatible"].get(key) != value for key, value in actual_compatible.items()):
            fail("consumed old-image provenance differs from its actual binary and independently read image metadata")
    checked = set()
    for label, target in manifest["targets"].items():
        mode = CONTROLS[label][0] if label != "head" else "both"
        if mode in ("bootstrap", "both") and "bootstrap" not in target:
            fail("required separate bootstrap executable is missing: " + label)
        if "bootstrap" in target:
            required_file(target["bootstrap"])
        if manifest["mode"] == "all" and mode in ("processes", "both") and not {"first", "next"} <= target.keys():
            fail("required cumulative fixture variants are missing: " + label)
        variants = [target] + [target[key] for key in ("first", "next", "c_before", "c_after") if key in target]
        if mode in ("bootstrap", "both"):
            if not {"c_before", "c_after", "census"} <= target.keys() or set(target["census"]) != {"prefix", "window", "window-next", "terminal"}:
                fail("required C-before/C-after integration candidates are missing: " + label)
            variants += list(target["census"].values())
        for variant in variants:
            if not variant["flags"]:
                fail("required binary build flags are missing")
            required_file(variant["broker"])
            required_file(variant["inventory"])
            source = checked_path(variant["source"])
            key = (variant["source"], variant["broker"], variant["inventory"])
            inventory = (root / variant["inventory"]).read_bytes()
            if key not in checked:
                if not source.is_dir():
                    fail("retained target source is missing")
                for path in source.rglob("*"):
                    if (path.is_file() or path.is_symlink()) and path.relative_to(root).as_posix() not in manifest["files"]:
                        fail("retained source file has no hash/link record: " + path.relative_to(root).as_posix())
                data = command([root / variant["broker"], "database-rights"], root, {"PATH": os.environ["PATH"]})
                if data != inventory:
                    fail("consumed executable's actual inventory/digest mismatch")
                checked.add(key)
            if json.loads(inventory)["migration_set_digest"] != variant["migration_set_digest"]:
                fail("consumed executable's actual inventory/digest mismatch")
    return manifest


def property_status(rows, property_name):
    found = [r["status"] for r in rows if r.get("property") == property_name]
    if not found or any(s not in ("PASS", "FAIL") for s in found):
        return "UNKNOWN"
    return "FAIL" if "FAIL" in found else "PASS"


def child(root, manifest, mode, label, properties, out):
    out.mkdir(parents=True)
    driver = root / manifest["driver"]["path"]
    target = manifest["targets"][label]
    source = root / target["source"]
    env = clean_env() | {"AUDIT_CHILD": "1", "AUDIT_BINARIES": str((root / target["broker"]).parent), "AUDIT_BROKER": str(root / target["broker"]), "AUDIT_AGENT_SECRETS": str(root / manifest["companions"]["agent-secrets"]), "AUDIT_EVIDENCE_FILE": str(out / "evidence.jsonl"), "AUDIT_LABEL": label,
        "AUDIT_SCRIPTS": str(source / "packages/envoy/scripts"), "AUDIT_SOURCE_ROOT": str(source), "AUDIT_PROPERTIES": ",".join(properties), "CIPHER_ROLE_BUILD": str(root), "CIPHER_ROLE_TARGET": label, "CIPHER_ROLE_OUT": str(out)}
    if manifest["mode"] == "all":
        env["AUDIT_PREVIOUS_BROKER"] = str(root / manifest["compatible"]["broker"])
    # Output can contain test fixture credentials on a library error. Read it in
    # memory, retain only the testing package's structural events. Never persist
    # or print raw stdout/stderr or whole exceptions from the driver.
    result = subprocess.run(["go", "tool", "test2json", "-t", "-p", PACKAGE, str(driver), "-test.v=test2json", "-test.run=^" + TESTS[mode] + "$", "-test.timeout=45m", "-test.parallel=1"], cwd=source / "packages/envoy/cmd/cipherd", env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    events = []
    unsafe_end = False
    for line in result.stdout.splitlines():
        try:
            event = json.loads(line)
        except (ValueError, TypeError):
            unsafe_end = True
            continue
        if event.get("Action") == "output":
            text = event.get("Output", "")
            if re.search(r"(^|\n)(panic:|fatal error:|testing: warning: no tests to run)|test timed out|runtime error:", text):
                unsafe_end = True
        else:
            events.append(event)
    if any(e.get("Test") not in (None, TESTS[mode]) and e.get("Action") in ("fail", "skip") for e in events):
        unsafe_end = True
    terminal = [e["Action"] for e in events if e.get("Test") == TESTS[mode] and e.get("Action") in ("pass", "fail", "skip")]
    verdict = terminal[0] if len(terminal) == 1 and not unsafe_end and not result.stderr else "unknown"
    rows = []
    evidence = out / "evidence.jsonl"
    if evidence.is_file():
        try:
            rows = [json.loads(line) for line in evidence.read_text().splitlines()]
        except (ValueError, TypeError):
            verdict = "unknown"
    complete = sum(r.get("case") == "scenario-complete" and r.get("status") == "PASS" for r in rows)
    if complete != 1 or any(r.get("label") != label for r in rows):
        verdict = "unknown"
    (out / "events.jsonl").write_text("".join(json.dumps(event, sort_keys=True) + "\n" for event in events))
    json_write(out / "run.json", {"test": TESTS[mode], "verdict": verdict, "exit": result.returncode, "scenario_complete_markers": complete})
    return rows, verdict


def scenarios(args):
    manifest = verify(args.binaries, args.mode)
    fresh(args.out)
    rows, verdict = child(args.binaries, manifest, args.mode, "head", PROPERTIES[args.mode], args.out / "head")
    statuses = {p: property_status(rows, p) for p in PROPERTIES[args.mode]}
    head_ok = verdict == "pass" and all(s == "PASS" for s in statuses.values())
    results = {"format": "cipher-role-process-result/1", "mode": args.mode, "head": manifest["head"], "manifest_sha256": sha(args.binaries / "manifest.json"), "head_verdict": verdict, "properties": statuses, "controls": []}
    caught_all = True
    # Controls run even when head fails: they remain unjudged, never caught.
    for control in manifest["controls"]:
        if control["mode"] != args.mode:
            continue
        selected = list(dict.fromkeys(control["must_fail"] + control["must_pass"]))
        observations, terminal = child(args.binaries, manifest, args.mode, control["label"], selected, args.out / "controls" / control["label"])
        states = {p: property_status(observations, p) for p in selected}
        unexpected = any(r.get("status") == "FAIL" and r.get("property") not in control["must_fail"] for r in observations)
        caught = head_ok and terminal == "fail" and not unexpected and all(states[p] == "FAIL" for p in control["must_fail"]) and all(states[p] == "PASS" for p in control["must_pass"])
        caught_all = caught_all and caught
        results["controls"].append({"label": control["label"], "verdict": terminal, "properties": states, "caught": caught})
    results["passed"] = head_ok and caught_all
    json_write(args.out / "result.json", results)
    json_write(args.out / "artifact-hashes.json", source_files(args.out))
    print(json.dumps(results, sort_keys=True))
    return 0 if results["passed"] else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    modes = parser.add_subparsers(dest="mode", required=True)
    build_parser = modes.add_parser("build")
    build_parser.add_argument("--source-root", type=absolute, required=True)
    build_parser.add_argument("--head", required=True)
    build_parser.add_argument("--mode", dest="build_mode", choices=("bootstrap", "all"), default="all",
                              help="bootstrap omits released-image inputs; all requires independently verified released-image extraction")
    build_parser.add_argument("--compatible-image")
    build_parser.add_argument("--out", type=absolute, required=True)
    for mode in TESTS:
        scenario = modes.add_parser(mode)
        scenario.add_argument("--binaries", type=absolute, required=True)
        scenario.add_argument("--out", type=absolute, required=True)
    args = parser.parse_args()
    if not os.environ.get("TMPDIR", "").startswith("/"):
        fail("TMPDIR must be an absolute scratch directory")
    # Live URLs, role passwords and signing keys belong only to scratch. A
    # private directory is not safe to archive merely because its mode is 0700.
    protected = [args.out]
    if args.mode != "build":
        protected.append(args.binaries)
    for name in ("TMPDIR", "GOTMPDIR"):
        value = os.environ.get(name)
        if value:
            scratch = absolute(value)
            if any(scratch.is_relative_to(root) for root in protected):
                fail(name + " must be outside every build/evidence artifact directory")
    if args.mode == "build":
        build(args)
        return 0
    if os.geteuid() == 0:
        fail("native PostgreSQL proof requires a non-root fixture account")
    return scenarios(args)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError, TypeError, argparse.ArgumentTypeError, subprocess.SubprocessError) as error:
        print("database-roles-check: " + str(error), file=sys.stderr)
        sys.exit(2)
