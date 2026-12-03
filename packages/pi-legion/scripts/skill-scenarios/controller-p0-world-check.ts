import {
  accessSync,
  closeSync,
  constants,
  fstatSync,
  openSync,
  readFileSync,
  statSync,
} from "node:fs";
import path from "node:path";

function fail(reason: string): never {
  console.error(reason);
  process.exit(1);
}

function readPaneEnv(file: string): Map<string, string> {
  let text: string;
  try {
    text = readFileSync(file, "utf8");
  } catch {
    fail(`cannot read the pane environment: ${file}`);
  }
  // launch_rpc exports each line literally, in order. Values may contain '=' or shell syntax.
  const env = new Map<string, string>();
  for (const line of text.split("\n")) {
    const at = line.indexOf("=");
    if (at < 1) continue;
    const name = line.slice(0, at);
    if (/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) env.set(name, line.slice(at + 1));
  }
  return env;
}

function readSettings(file: string): string | undefined {
  try {
    const named = statSync(file, { throwIfNoEntry: false });
    if (!named) return;
    if (!named.isFile()) fail(`the settings file is not a regular file: ${file}`);
    // If the file is replaced with a FIFO after stat, open must still not block.
    const fd = openSync(file, constants.O_RDONLY | constants.O_NONBLOCK);
    try {
      if (!fstatSync(fd).isFile()) fail(`the settings file is not a regular file: ${file}`);
      return readFileSync(fd, "utf8");
    } finally {
      closeSync(fd);
    }
  } catch {
    fail(`cannot read the settings file: ${file}`);
  }
}

const SETTINGS_SPACE = /\p{White_Space}/u;

// Match strings.TrimSpace in cipher's config reader, including Unicode whitespace.
function trimSettings(text: string): string {
  let start = 0;
  let end = text.length;
  while (start < end && SETTINGS_SPACE.test(text.charAt(start))) start++;
  while (end > start && SETTINGS_SPACE.test(text.charAt(end - 1))) end--;
  return text.slice(start, end);
}

function checkSettings(file: string) {
  const settings = readSettings(file);
  if (settings === undefined) return;
  for (const raw of settings.split("\n")) {
    const line = trimSettings(raw);
    if (line.startsWith("#")) continue;
    const at = line.indexOf("=");
    if (
      at >= 0 &&
      trimSettings(line.slice(0, at)) === "AGENT_SECRETS_URL" &&
      trimSettings(line.slice(at + 1)) !== ""
    ) {
      fail(`the settings file names a broker: ${file}`);
    }
  }
}

function executableAt(file: string) {
  try {
    const info = statSync(file, { bigint: true });
    if (!info.isFile()) return;
    accessSync(file, constants.X_OK);
    return info;
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR" || code === "EACCES" || code === "ELOOP") return;
    fail(`cannot check for an agent-secrets executable: ${file}`);
  }
}

function clientPath(dir: string) {
  // Keep symlink/.. components: the kernel resolves them when searching PATH.
  return `${dir}${dir.endsWith("/") ? "" : "/"}agent-secrets`;
}

function checkClients(
  panePath: string | undefined,
  cwd: string,
  shimDir: string,
  fixedDir: string
) {
  const shim = clientPath(shimDir);
  const shimInfo = executableAt(shim);
  function check(candidate: string) {
    const info = candidate === shim ? shimInfo : executableAt(candidate);
    if (!info) return false;
    if (!shimInfo || info.dev !== shimInfo.dev || info.ino !== shimInfo.ino) {
      fail(`another agent-secrets executable: ${candidate}`);
    }
    return true;
  }
  let reachable = false;
  for (const entry of panePath?.split(":") ?? []) {
    const dir = path.isAbsolute(entry) ? entry : entry ? `${cwd}/${entry}` : cwd;
    if (check(clientPath(dir))) reachable = true;
  }
  check(clientPath(fixedDir));
  if (!reachable) fail(`the pane PATH cannot reach the agent-secrets shim: ${shim}`);
}

const [, , pane, shimDir, fixedDir, passwdHome] = process.argv;
if (!pane || !shimDir || !fixedDir || !passwdHome || !path.isAbsolute(passwdHome)) {
  fail(
    "usage: controller-p0-world-check.ts <pane.env> <shim directory> <fixed client directory> <absolute passwd home>"
  );
}
const env = readPaneEnv(pane);
for (const name of env.keys()) {
  if (
    name === "AGENT_SECRETS_URL" ||
    name === "DISPATCH_TOKEN_BROKER" ||
    (name.startsWith("AGENT_SECRETS_") && /_(?:URL|SOCK|HOST)$/.test(name))
  ) {
    fail(`the pane environment sets ${name}`);
  }
}

// launch_rpc changes into the run's cwd before exporting the pane environment.
const cwd = `${path.dirname(path.resolve(pane))}/cwd`;
// cipher's clientConfigPath uses filepath.Join; only relative homes are relative to the pane.
const paneSettings = path.resolve(
  cwd,
  env.get("HOME") || passwdHome,
  ".config/agent-secrets/config"
);
const passwdSettings = path.join(passwdHome, ".config/agent-secrets/config");
checkSettings(paneSettings);
if (passwdSettings !== paneSettings) checkSettings(passwdSettings);
checkClients(env.get("PATH"), cwd, shimDir, fixedDir);
