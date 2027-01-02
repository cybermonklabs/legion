#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
output=${1:?output directory required}
revision=${2:?worker source revision required}
image=${3:?base worker image required}
earlier=2813455c6c51116ad293e6ee8592373145ff88ee
source_path=packages/daemon/internal/launcher/roleinit_linux.go

[[ $image =~ @sha256:[a-f0-9]{64}$ ]]
[[ $(git -C "$root" rev-parse HEAD) == "$revision" ]]
stamp=$(bash "$root/scripts/daemon-contract-order.sh" --stamp "$revision")
[[ -n $stamp ]]
mkdir -p "$output"
python3 -I - "$root" "$output" "$source_path" "$earlier" <<'PY'
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys

root, output, source_path, revision = sys.argv[1:]
output = Path(output).resolve()
source = Path(root, source_path)
old = subprocess.check_output(["git", "-C", root, "show", f"{revision}:{source_path}"], text=True)
pattern = r"(?ms)^func roleWorkspace\(ctx context.Context\) error \{.*?^\}\n"
original = re.findall(pattern, old)
current = re.findall(pattern, source.read_text())
if len(original) != 1 or len(current) != 1 or "TaskWorktreeNameVariable" in original[0] or "TaskWorktreeNameVariable" not in current[0]:
    sys.exit("cannot isolate the earlier roleWorkspace implementation and its current replacement")
wrapper = r"""func roleWorkspace(ctx context.Context) error {
	switch os.Getenv("WORKSPACE_PROOF_INITIALIZER") {
	case "earlier":
		return workspaceProofEarlier(ctx)
	case "fallback":
		name := os.Getenv(workspace.TaskWorktreeNameVariable)
		revision := os.Getenv(workspace.TaskWorktreeHeadVariable)
		err := workspaceProofCurrent(ctx)
		var unavailable *workspace.TaskCheckoutUnavailable
		if name == "" || revision == "" || !errors.As(err, &unavailable) || unavailable.Revision != revision {
			return err
		}
		receipt := fmt.Sprintf("%s\t%s\t%s\n", name, revision, err)
		if err := os.WriteFile("/legion/scratch/workspace-proof/fallback-refusal", []byte(receipt), 0644); err != nil {
			return err
		}
		if err := errors.Join(os.Unsetenv(workspace.TaskWorktreeNameVariable), os.Unsetenv(workspace.TaskWorktreeHeadVariable)); err != nil {
			return err
		}
	}
	return workspaceProofCurrent(ctx)
}

"""
earlier_body = original[0].replace("func roleWorkspace(", "func workspaceProofEarlier(", 1)
current_body = current[0].replace("func roleWorkspace(", "func workspaceProofCurrent(", 1)
replacement, count = re.subn(pattern, lambda _: wrapper + earlier_body + "\n" + current_body, source.read_text())
if count != 1:
    sys.exit(f"the overlay replaced {count} functions, expected one")
replacement_path = output / source.name
replacement_path.write_text(replacement)
(output / "overlay.json").write_text(json.dumps({"Replace": {str(source): str(replacement_path)}}))
print(f"earlier roleWorkspace source {revision}; body sha256 {hashlib.sha256(original[0].encode()).hexdigest()}")
PY
CGO_ENABLED=0 go -C "$root/packages/daemon" build -mod=readonly -overlay "$output/overlay.json" \
  -ldflags "-X main.revision=$revision -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$stamp" \
  -o "$output/legion" ./cmd/legion
printf 'FROM %s\nCOPY --chmod=0755 legion /opt/legion/bin/legion\nLABEL dev.legion.workspace-initializer=%s\n' "$image" "$earlier" > "$output/Dockerfile"
