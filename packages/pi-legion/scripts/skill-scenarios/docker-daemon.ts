import path from "node:path";

const adapter = path.join(import.meta.dir, "../../../../scripts/e2e/lib/docker-call.sh");

// A docker client on PATH is not a daemon: the team session image ships the client to sessions
// that run none, so a test that needs Docker asks the daemon for its version.
export function dockerDaemonAnswers(
  env: Record<string, string | undefined> = process.env
): boolean {
  const version = Bun.spawnSync(
    [
      "/bin/bash",
      "-c",
      `source "$1" &&
docker_call 30 '' docker version --format '{{.Server.Version}}' &&
[ "$rig_docker_complete" = yes ]`,
      "docker-daemon",
      adapter,
    ],
    { env, stdout: "pipe", stderr: "ignore" }
  );
  return version.exitCode === 0 && version.stdout.toString().trim() !== "";
}
