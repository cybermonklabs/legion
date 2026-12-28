import collections
import json
import subprocess
from pathlib import Path

MAIN = "fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44"
OPENAPI = "dd30a48da64e6f6397789b45c74b69c7cad2b250"
MODULES = "a7598f4fc5acfd5b941f0892ea97d44b8f413c1d"
TEXT = "1d16260901075df30fe4344763abd685a0cd4779"
API = "packages/envoy/internal/dispatch/api/"
V1 = "packages/contracts/schemas/dispatch-openapi/"
V2 = "packages/contracts/schemas/dispatch-openapi-v2/"
PATTERN = r"dispatch-openapi(-v2)?([.]json|/)|dispatch_openapi|openapi-files|openapifiles|adopt-api-layout|OpenAPIDocumentPath|dispatch-api(-v2)?[.]generated|gen-api[.]ts|gen:api|api_documents|api_generated|openapi_check"


def git(*arguments, expected=0):
    proc = subprocess.run(["git", *arguments], check=False, capture_output=True, text=True)
    if proc.returncode != expected:
        raise SystemExit(f"git {arguments!r} wanted exit {expected}, got {proc.returncode}: {proc.stderr or proc.stdout}")
    return proc.stdout.splitlines()


def files(revision):
    refs = set(git("ls-tree", "-r", "--name-only", revision))
    if not {"AGENTS.md", "packages/contracts/BUILD.bazel", API + "routes_table.go"} <= refs:
        raise ValueError(f"{revision} did not enumerate the named repository")
    return refs


def refuses_tracked_documents(refs):
    tracked = {name for name in refs if name.startswith((V1, V2))}
    if tracked:
        raise ValueError(f"{len(tracked)} tracked fragments")


main_files, openapi_files = files(MAIN), files(OPENAPI)
for label, population in (("main", main_files), ("candidate with one tracked fragment restored", openapi_files | {sorted(main_files & {p for p in main_files if p.startswith(V2)})[0]})):
    try:
        refuses_tracked_documents(population)
    except ValueError as error:
        print(f"CONTROL {label}: {error}")
    else:
        raise AssertionError(f"{label} must have failed tracking check")
refuses_tracked_documents(openapi_files)
print(f"{OPENAPI}: no tracked schema fragment among {len(openapi_files)} paths")

openapi_conflict_result = git("merge-tree", "--write-tree", "--name-only", "--no-messages", OPENAPI, MAIN, expected=1)
if len(openapi_conflict_result) < 2 or len(openapi_conflict_result[0]) != 40:
    raise ValueError("OpenAPI merge did not enumerate conflict paths")
merge_tree, *conflicts = openapi_conflict_result
counts = collections.Counter("v1" if path.startswith(V1) else "v2" if path.startswith(V2) else "other" for path in conflicts)
readers = {}
for revision in (MAIN, OPENAPI):
    readers[revision] = git("grep", "-l", "-E", PATTERN, revision, "--", ".", f":!{V1}**", f":!{V2}**")
    if len(readers[revision]) < 2:
        raise ValueError(f"{revision}: missing OpenAPI reader population")
    print(f"{revision}: {len(readers[revision])} paths match the approved reader census (includes test records and history)")

route_counts = {}
for revision in (MAIN, TEXT, MODULES, OPENAPI):
    paths = files(revision)
    route_counts[revision] = {
        "route_text_files": sorted(p for p in paths if p.startswith(API + "route_text_")),
        "v2_route_files_in_api": sum(p.startswith(API + "route_api_v2") for p in paths),
        "v1_tracked_fragments": sum(p.startswith(V1) for p in paths),
        "v2_tracked_fragments": sum(p.startswith(V2) for p in paths),
    }
    if not route_counts[revision]["v2_route_files_in_api"]:
        raise ValueError(f"{revision} produced no v2 declarations to count")
    print(revision, {key: len(value) if isinstance(value, list) else value for key, value in route_counts[revision].items()})

print(f"{OPENAPI} vs {MAIN}: {len(conflicts)} conflict paths {dict(counts)}")
print("Unresolved non-generated paths:")
for path in conflicts:
    if not path.startswith((V1, V2)):
        print(path)

Path(".git/route_inventory.json").write_text(json.dumps({"main": MAIN, "openapi": OPENAPI, "openapi_conflict_tree": merge_tree, "conflict_counts": counts, "conflict_paths": conflicts, "route_counts": route_counts, "reader_census": readers}, indent=2) + "\n")
