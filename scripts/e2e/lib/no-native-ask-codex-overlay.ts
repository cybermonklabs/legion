import { mkdirSync } from "node:fs";
import { join } from "node:path";

const mountManagedConfig = `
set -euo pipefail
managed=$1
mountpoint=$2
shift 2
mount --make-rprivate /
mount -t overlay overlay -o "lowerdir=$mountpoint:/etc,userxattr" /etc
mount --bind "$managed" /etc/codex
exec setpriv --bounding-set=-all --inh-caps=-all --ambient-caps=-all "$@"
`;

export function managedCodexCommand(directory: string, managed: string, argv: string[]) {
  const mountpoint = join(directory, "managed-etc");
  mkdirSync(join(mountpoint, "codex"), { recursive: true });
  return [
    "unshare",
    "--user",
    "--map-current-user",
    "--mount",
    "--keep-caps",
    "/bin/bash",
    "-c",
    mountManagedConfig,
    "managed Codex configuration",
    managed,
    mountpoint,
    ...argv,
  ];
}
