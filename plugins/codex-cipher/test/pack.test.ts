import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import * as path from "node:path";
import { pluginSkills } from "../../../scripts/plugin-skills";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const SKILLS = path.join(REPO_ROOT, "skills");

function allFiles(directory: string): string[] {
	const result: string[] = [];
	for (const name of readdirSync(directory)) {
		const full = path.join(directory, name);
		if (statSync(full).isDirectory()) {
			result.push(...allFiles(full));
		} else {
			result.push(full);
		}
	}
	return result;
}

describe("the packed @sjawhar/codex-cipher", () => {
	const scratch = mkdtempSync(path.join(tmpdir(), "codex-cipher-pack-"));
	let tarball = "";
	let listing: string[] = [];
	let unpacked = "";

	afterAll(() => {
		rmSync(scratch, { recursive: true, force: true });
	});

	beforeAll(() => {
		const dest = path.join(scratch, "out");
		Bun.spawnSync(["mkdir", "-p", dest]);
		const pack = Bun.spawnSync(["bun", "pm", "pack", "--destination", dest], {
			cwd: PACKAGE_ROOT,
			stderr: "pipe",
		});
		if (pack.exitCode !== 0) {
			console.error("pack stderr:", pack.stderr.toString());
		}
		expect(pack.exitCode).toBe(0);
		tarball =
			readdirSync(dest)
				.filter((f) => f.endsWith(".tgz"))
				.map((f) => path.join(dest, f))[0] ?? "";
		expect(tarball).toBeTruthy();

		listing = Bun.spawnSync(["tar", "tvzf", tarball]).stdout.toString().split("\n").filter(Boolean);

		unpacked = path.join(scratch, "plugin");
		Bun.spawnSync(["mkdir", "-p", unpacked]);
		expect(
			Bun.spawnSync(["tar", "xzf", tarball, "-C", unpacked, "--strip-components=1"]).exitCode,
		).toBe(0);
	});

	test("skills/ holds exactly the skills whose front matter names codex-cipher", () => {
		const members = pluginSkills(SKILLS, "codex-cipher");
		expect(members.length).toBeGreaterThan(0);
		expect(members).toContain("agent-secrets");
		const shipped = readdirSync(path.join(unpacked, "skills")).filter((n) => n !== ".gitkeep").sort();
		expect(shipped).toEqual(members);
	});

	test("every file of each shipped skill matches the canonical source", () => {
		const members = pluginSkills(SKILLS, "codex-cipher");
		for (const skill of members) {
			const packedRoot = path.join(unpacked, "skills", skill);
			const canonicalRoot = path.join(SKILLS, skill);
			const packedFiles = allFiles(packedRoot)
				.map((f) => path.relative(packedRoot, f))
				.sort();
			const canonicalFiles = allFiles(canonicalRoot)
				.map((f) => path.relative(canonicalRoot, f))
				.sort();
			expect(packedFiles).toEqual(canonicalFiles);
			for (const rel of packedFiles) {
				expect(readFileSync(path.join(packedRoot, rel), "utf8")).toEqual(
					readFileSync(path.join(canonicalRoot, rel), "utf8"),
				);
			}
		}
	});

	test("the manifest has name 'codex-cipher', version matching package.json, no hooks or MCP servers", () => {
		const pluginJson = JSON.parse(
			readFileSync(path.join(unpacked, ".codex-plugin", "plugin.json"), "utf8"),
		);
		const packageJson = JSON.parse(readFileSync(path.join(unpacked, "package.json"), "utf8"));
		expect(pluginJson.name).toBe("codex-cipher");
		expect(pluginJson.version).toBe(packageJson.version);
		expect(pluginJson.skills).toBe("./skills/");
		expect(pluginJson.hooks).toBeUndefined();
		expect(pluginJson.mcpServers).toBeUndefined();
	});

	test("no packed member is writable by group or others", () => {
		const writable = listing.filter((line) => {
			const mode = line.slice(0, 10);
			return mode[5] === "w" || mode[8] === "w";
		});
		expect(writable).toEqual([]);
	});

	test("the postpack removes skills/agent-secrets", () => {
		expect(existsSync(path.join(PACKAGE_ROOT, "skills", "agent-secrets"))).toBe(false);
	});
});
