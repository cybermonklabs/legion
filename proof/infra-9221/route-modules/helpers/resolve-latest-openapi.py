import os
from pathlib import Path
import re
import subprocess
import tempfile

BASE = "096df1fd85775588ff1ec06fcfc07384b0d52f8a"
FEATURE = "c2cc69c038687bc273c5a53b7d45a16a1dbd0990"
WORK = Path(tempfile.mkdtemp(prefix="openapi-latest-"))
ENV = {**os.environ, "GIT_INDEX_FILE": str(WORK / "index"), "GIT_NO_LAZY_FETCH": "1"}
DOCS = "docs/site/src/content/docs/dispatch/server/"
ERRORS = DOCS + "api-errors.md"
PAST = DOCS + "reads-at-a-past-time.md"
EDITOR = "packages/proof-editor/package.json"
TRACKING = ["packages/contracts/schemas/dispatch-openapi", "packages/contracts/schemas/dispatch-openapi-v2", "packages/envoy/internal/dispatch/openapifiles", "packages/contracts/scripts/openapi-files.ts", "packages/contracts/scripts/adopt-api-layout.sh"]


def git(*args, data=None):
    return subprocess.check_output(["git", *args], input=data, env=ENV).decode().strip()


def path_at(ref, path):
    return subprocess.check_output(["git", "show", f"{ref}:{path}"], env=ENV).decode()


result = subprocess.run(["git", "merge-tree", "--write-tree", "--name-only", "--no-messages", FEATURE, BASE], env=ENV, capture_output=True, text=True)
assert result.returncode == 1, result.stderr
raw_tree, *conflicts = result.stdout.strip().splitlines()
assert set(conflicts) == {ERRORS, PAST, EDITOR}, conflicts
assert all(path_at(raw_tree, path).count("<<<<<<< ") == 1 for path in conflicts)
git("read-tree", raw_tree)

errors = path_at(BASE, ERRORS)
legacy = "For a v2 operation's declared refusal codes and statuses, read `x-refusal-codes`, or where it has none its description, in its file under [`dispatch-openapi-v2/paths/`](https://github.com/cybermonklabs/legion/tree/main/packages/contracts/schemas/dispatch-openapi-v2/paths)."
replacement = "For a v2 operation's declared refusal codes and statuses, read `x-refusal-codes` or the operation's description in `GET /api/v2/openapi`.\nTo read the document for a checkout, install the dependencies and run `bun run gen:api` in `packages/contracts`.\nIt writes `packages/contracts/generated/dispatch-api-v2/openapi.json`."
assert errors.count(legacy) == 1
errors = errors.replace(legacy, replacement)

past = path_at(BASE, PAST)
assert "schemas/dispatch-openapi" not in past and "progress.tasks" in past
editor = path_at(raw_tree, EDITOR)
existing = re.search(r"^<<<<<<< .*?^>>>>>>> [^\n]*\n", editor, re.DOTALL | re.MULTILINE)
assert existing and "tsgo --noEmit" in existing[0] and "DISPATCH_OPENAPI_PREBUILT" in existing[0]
editor = editor[:existing.start()] + r'    "typecheck": "if [ \"${DISPATCH_OPENAPI_PREBUILT:-}\" != 1 ]; then bun ../contracts/scripts/gen-api.ts; fi && bun x --no-install tsgo --noEmit",' + "\n" + editor[existing.end():]

for path, text in [(ERRORS, errors), (PAST, past), (EDITOR, editor)]:
    assert "<<<<<<< " not in text and "schemas/dispatch-openapi" not in text
    (WORK / Path(path).name).write_text(text)
    blob = git("hash-object", "-w", "--stdin", data=text.encode())
    git("update-index", "--cacheinfo", f"100644,{blob},{path}")

tree = git("write-tree")
assert len(git("ls-tree", "-r", "--name-only", BASE).splitlines()) > 40000
assert git("ls-tree", "-r", "--name-only", BASE, "--", *TRACKING)
assert not git("ls-tree", "-r", "--name-only", tree, "--", *TRACKING)
commit = git("commit-tree", tree, "-p", FEATURE, "-p", BASE, "-m", "Reconcile generated OpenAPI output with current Dispatch docs and typechecking")
git("update-ref", "refs/heads/route-modules-096-12451", commit, "0" * 40)
print("OpenAPI", commit, "tree", tree, "resolution files", WORK)
