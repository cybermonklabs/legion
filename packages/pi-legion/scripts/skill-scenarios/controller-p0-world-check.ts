import {
  accessSync,
  closeSync,
  constants,
  fstatSync,
  openSync,
  readFileSync,
  realpathSync,
  statSync,
} from "node:fs";
import path from "node:path";

class WorldCheckError extends Error {}

function fail(reason: string): never {
  throw new WorldCheckError(reason);
}

function readPaneEnv(file: string): Map<string, string> {
  let text: string;
  try {
    text = readFileSync(file, "utf8");
  } catch {
    fail("cannot read the pane environment");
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

function readRegularFile(file: string, role: string): string | undefined {
  try {
    const named = statSync(file, { throwIfNoEntry: false });
    if (!named) return;
    if (!named.isFile()) fail(`${role} is not a regular file`);
    // If the file is replaced with a FIFO after stat, open must still not block.
    const fd = openSync(file, constants.O_RDONLY | constants.O_NONBLOCK);
    try {
      if (!fstatSync(fd).isFile()) fail(`${role} is not a regular file`);
      return readFileSync(fd, "utf8");
    } finally {
      closeSync(fd);
    }
  } catch (error) {
    if (error instanceof WorldCheckError) throw error;
    fail(`cannot read ${role}`);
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

function checkSettings(file: string, role: string) {
  const settings = readRegularFile(file, role);
  if (settings === undefined) return;
  for (const raw of settings.split("\n")) {
    const at = raw.indexOf("=");
    if (
      at >= 0 &&
      trimSettings(raw.slice(0, at)) === "AGENT_SECRETS_URL" &&
      trimSettings(raw.slice(at + 1)) !== ""
    ) {
      fail(`${role} names a broker`);
    }
  }
}

function isObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function readJsonObject(file: string, role: string): Record<string, unknown> {
  const text = readRegularFile(file, role);
  if (text === undefined) fail(`cannot read ${role}`);
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    fail(`${role} is not valid JSON`);
  }
  if (!isObject(value)) fail(`${role} is not a JSON object`);
  return value;
}

const PROFILE_INVENTORY = "the controller profile's plugin inventory";
const PLUGIN_MANIFEST = "an enabled plugin manifest";

export function readPluginBinDirs(file: string): string[] {
  const inventory = readJsonObject(file, PROFILE_INVENTORY);
  // The rig installs local npm packages only. Refuse any listing we cannot enumerate.
  if (
    !Array.isArray(inventory.npm) ||
    !Array.isArray(inventory.marketplace) ||
    inventory.marketplace.length !== 0 ||
    Object.keys(inventory).length !== 2
  ) {
    fail(`${PROFILE_INVENTORY} is invalid`);
  }

  const dirs: string[] = [];
  for (const plugin of inventory.npm) {
    if (
      !isObject(plugin) ||
      typeof plugin.enabled !== "boolean" ||
      typeof plugin.path !== "string" ||
      !path.isAbsolute(plugin.path) ||
      plugin.path.includes("\0")
    ) {
      fail(`${PROFILE_INVENTORY} is invalid`);
    }
    if (!plugin.enabled) continue;

    // A local install links node_modules to its package root. Read that package, not
    // the listing's summary, and resolve its bin entries from the real root.
    let root: string;
    try {
      root = realpathSync(plugin.path);
    } catch {
      fail("cannot resolve an enabled plugin package");
    }
    const pkg = readJsonObject(path.join(root, "package.json"), PLUGIN_MANIFEST);
    if (pkg.omp === undefined) {
      if (pkg.pi !== undefined) fail("unsupported enabled plugin manifest");
      continue;
    }
    if (!isObject(pkg.omp)) fail(`${PLUGIN_MANIFEST} is invalid`);
    const bins = pkg.omp.bin;
    if (bins === undefined) continue;
    if (!Array.isArray(bins)) fail(`${PLUGIN_MANIFEST} is invalid`);
    for (const bin of bins) {
      if (typeof bin !== "string" || bin === "" || path.isAbsolute(bin) || bin.includes("\0")) {
        fail(`${PLUGIN_MANIFEST} is invalid`);
      }
      const dir = path.resolve(root, bin);
      const relative = path.relative(root, dir);
      if (relative === ".." || relative.startsWith("../")) fail(`${PLUGIN_MANIFEST} is invalid`);
      dirs.push(dir);
    }
  }
  return dirs;
}

function executableAt(file: string, role: string) {
  try {
    const info = statSync(file, { bigint: true });
    if (!info.isFile()) return;
    accessSync(file, constants.X_OK);
    return info;
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR" || code === "EACCES" || code === "ELOOP") return;
    fail(`cannot check for an agent-secrets executable in ${role}`);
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
  fixedDir: string,
  pluginDirs: string[]
) {
  const shim = clientPath(shimDir);
  const shimInfo = executableAt(shim, "the pane's PATH");
  function check(candidate: string, role: string) {
    const info = candidate === shim ? shimInfo : executableAt(candidate, role);
    if (!info) return false;
    if (!shimInfo || info.dev !== shimInfo.dev || info.ino !== shimInfo.ino) {
      fail(`another agent-secrets executable in ${role}`);
    }
    return true;
  }
  let reachable = false;
  for (const [index, entry] of (panePath?.split(":") ?? []).entries()) {
    const dir = path.isAbsolute(entry) ? entry : entry ? `${cwd}/${entry}` : cwd;
    if (check(clientPath(dir), `entry ${index + 1} of the pane's PATH`)) reachable = true;
  }
  check(clientPath(fixedDir), "/opt/legion/bin");
  for (const dir of pluginDirs) check(clientPath(dir), "a plugin bin directory");
  if (!reachable) fail("the pane PATH cannot reach the agent-secrets shim");
}

function checkWorld() {
  const [, , pane, shimDir, fixedDir, passwdHome, inventory] = process.argv;
  if (!pane || !shimDir || !fixedDir || !passwdHome || !path.isAbsolute(passwdHome)) {
    fail(
      "usage: controller-p0-world-check.ts <pane.env> <shim directory> <fixed client directory> <absolute passwd home> [plugin inventory]"
    );
  }
  const env = readPaneEnv(pane);
  for (const name of env.keys()) {
    if (
      name === "DISPATCH_TOKEN_BROKER" ||
      (name.startsWith("AGENT_SECRETS_") && /_(?:URL|SOCK|HOST)$/.test(name))
    ) {
      fail(`the pane environment sets ${name}`);
    }
  }

  // launch_rpc changes into the run's cwd before exporting the pane environment.
  const cwd = `${path.dirname(path.resolve(pane))}/cwd`;
  // cipher's clientConfigPath uses filepath.Join; only relative homes are relative to the pane.
  const paneHome = env.get("HOME");
  const paneSettings = paneHome
    ? path.resolve(cwd, paneHome, ".config/agent-secrets/config")
    : undefined;
  const passwdSettings = path.join(passwdHome, ".config/agent-secrets/config");
  if (paneSettings !== undefined) {
    checkSettings(paneSettings, "the settings file under the pane's HOME");
  }
  if (passwdSettings !== paneSettings) {
    checkSettings(passwdSettings, "the settings file under the password-file home");
  }
  const pluginDirs = inventory === undefined ? [] : readPluginBinDirs(inventory);
  checkClients(env.get("PATH"), cwd, shimDir, fixedDir, pluginDirs);
}

if (import.meta.main) {
  try {
    checkWorld();
  } catch (error) {
    const reason =
      error instanceof WorldCheckError
        ? error.message
        : "cannot complete the controller world check";
    console.error(reason);
    process.exit(1);
  }
}
