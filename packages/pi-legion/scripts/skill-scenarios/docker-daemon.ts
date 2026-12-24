// A docker client on PATH is not a daemon: the team session image ships the client to sessions
// that run none, so a test that needs Docker asks the daemon for its version.
export function dockerDaemonAnswers(
  env: Record<string, string | undefined> = process.env
): boolean {
  const docker = Bun.which("docker", { PATH: env.PATH ?? "" });
  if (docker === null) return false;
  const version = Bun.spawnSync([docker, "version", "--format", "{{.Server.Version}}"], {
    env,
    stdout: "pipe",
    stderr: "ignore",
    timeout: 30_000,
  });
  return version.exitCode === 0 && version.stdout.toString().trim() !== "";
}
