import "../../cipher-client/test/no-outside-services-preload";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const directory = mkdtempSync(join(tmpdir(), "pi-envoy-test-settings-"));
process.once("exit", () => rmSync(directory, { recursive: true, force: true }));
const config = join(directory, "envoy.json");
writeFileSync(config, "{}\n");
delete process.env.OMP_PROFILE;
delete process.env.PI_CODING_AGENT_DIR;
delete process.env.CLAUDE_CONFIG_DIR;
process.env.ENVOY_CONFIG_FILE = config;
