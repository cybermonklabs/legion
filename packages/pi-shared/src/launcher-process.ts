import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher";

export function launcherRunsProcess(env: NodeJS.ProcessEnv): boolean {
  return (env[LAUNCHER_SOCKET_VARIABLE]?.trim() ?? "") !== "";
}
