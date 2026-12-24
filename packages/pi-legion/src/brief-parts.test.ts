import { expect, test } from "bun:test";
import { existsSync, mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";

const skill = path.resolve(import.meta.dir, "../../../skills/sdd");
const script = path.join(skill, "scripts/brief-parts.sh");
const approve = " <!-- review_on_github: approve -->";
const comment = " <!-- review_on_github: comment -->";
const commit = "a".repeat(40);
const repo = "cybermonklabs/legion";
const roles = "packages/daemon/internal/prompts/roles";
const mechanics = "## How you run\n\n- Text from Legion's mechanics fragment.\n";
const scratch = temporaryTmpdir("sdd-brief-parts");

function run(args: string[], tmp: string) {
  const result = Bun.spawnSync(["bash", script, ...args], {
    env: { ...process.env, PATH: `${tmp}:${process.env.PATH ?? ""}` },
  });
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

function filter(mode: "--approve" | "--cut", text: string) {
  const tmp = mkdtempSync(path.join(scratch, "case-"));
  const file = path.join(tmp, "part.md");
  writeFileSync(file, text);
  return run([mode, file], tmp);
}

function whole(above: string) {
  return `# Reviewer\n\n## Principles\n\n${above}\n## Working with Legion\n\n- daemon step\n`;
}

function serve(
  layout: "core" | "whole",
  fragment: string | null,
  fault?: "http" | "read" | "common.md" | "implementer.md" | "mechanics-http",
  legacyFragment?: string
) {
  const tmp = mkdtempSync(path.join(scratch, "case-"));
  writeFileSync(
    path.join(tmp, "curl"),
    `#!/usr/bin/env bash
fixture="\${0%/*}/\${6#https://}"
if [[ -f "$fixture.http" ]]; then
  cat "$fixture.http"
elif [[ -f "$fixture" ]]; then
  command -p cat "$fixture" > "$3"
  if [[ -f "$fixture.read-error" ]]; then
    : > "$3.read-error"
  fi
  printf 200
else
  printf 404
fi
`,
    { mode: 0o755 }
  );
  const raw = path.join(tmp, `raw.githubusercontent.com/${repo}/${commit}/${roles}`);
  const roleDir = layout === "core" ? path.join(raw, "core") : raw;
  mkdirSync(roleDir, { recursive: true });
  writeFileSync(path.join(roleDir, "common.md"), "# Common\n");
  writeFileSync(
    path.join(roleDir, "implementer.md"),
    layout === "core"
      ? "# Implementer\n"
      : "# Implementer\n\n## Working with Legion\n\n- daemon step\n"
  );
  if (fault === "common.md" || fault === "implementer.md") {
    writeFileSync(path.join(roleDir, fault), "\n\t \n");
  }
  if (fault === "http") {
    mkdirSync(path.join(raw, "core"), { recursive: true });
    writeFileSync(path.join(raw, "core/common.md.http"), "503");
  }
  if (fault === "read") {
    writeFileSync(path.join(raw, "core/common.md.read-error"), "");
    writeFileSync(
      path.join(tmp, "cat"),
      `#!/usr/bin/env bash
if [[ -f "$1.read-error" ]]; then
  printf '# Partial common instructions\\n'
  exit 1
fi
command -p cat "$@"
`,
      { mode: 0o755 }
    );
  }
  if (fragment !== null) {
    writeFileSync(path.join(raw, "..", "interactive.md"), fragment);
  }
  if (legacyFragment !== undefined) {
    mkdirSync(path.join(raw, "mechanics"));
    writeFileSync(path.join(raw, "mechanics/interactive.md"), legacyFragment);
  }
  if (fault === "mechanics-http") {
    writeFileSync(path.join(raw, "..", "interactive.md.http"), "503");
  }
  return run(["implement", commit], tmp);
}

test("a raw split-layout probe failure does not silently use the whole-file layout", () => {
  const result = serve("whole", mechanics, "http");
  expect(result.code).toBe(1);
  expect(result.stdout).toBe("");
  expect(result.stderr).toContain("core/common.md (HTTP 503)");
});

test("HTTP 200 with a partial local read prints no brief", () => {
  const result = serve("core", mechanics, "read");
  expect(result.code).toBe(1);
  expect(result.stdout).toBe("");
  expect(result.stderr).toContain("core/common.md (could not read response body)");
});

test.each(["common.md", "implementer.md"] as const)("a blank core/%s prints no brief", (part) => {
  const result = serve("core", mechanics, part);
  expect([result.code, result.stdout]).toEqual([1, ""]);
  expect(result.stderr).toContain(`core/${part} (HTTP 200, blank body)`);
});

test("cuts the daemon section and keeps only the approving variant", () => {
  const result = filter(
    "--cut",
    whole(`- plain\n- approve line${approve}\n- comment line${comment}\n`)
  );
  expect(result.code, result.stderr).toBe(0);
  expect(result.stdout).toBe("# Reviewer\n\n## Principles\n\n- plain\n- approve line\n\n");
});

test.each([
  ["# Reviewer\n\n- plain\n", '0 "## Working with Legion" headings'],
  [`${whole("- plain\n")}## Working with Legion\n`, '2 "## Working with Legion" headings'],
  ["\n## Working with Legion\n\n- daemon step\n", "no text above"],
  [whole("- maybe line <!-- review_on_github: maybe -->\n"), "names neither approve nor comment"],
  [whole("- an <!-- aside --> in text\n"), "still holds <!--"],
])("rejects an unreadable old role file: %s", (text, why) => {
  const result = filter("--cut", text);
  expect(result.code).toBe(1);
  expect(result.stdout).toBe("");
  expect(result.stderr).toContain(why);
  expect(result.stderr).toContain("role prompt unavailable");
});

test("filters the common fragment and rejects a stray comment", () => {
  const kept = filter(
    "--approve",
    `## In every role\n\n- plain\n- approve line${approve}\n- comment line${comment}\n`
  );
  expect(kept.code, kept.stderr).toBe(0);
  expect(kept.stdout).toBe("## In every role\n\n- plain\n- approve line\n");
  const refused = filter("--approve", "## In every role\n\n- an <!-- aside --> in text\n");
  expect(refused.code).toBe(1);
  expect(refused.stdout).toBe("");
  expect(refused.stderr).toContain("still holds <!--");
  expect(refused.stderr).toContain("role prompt unavailable");
});

test.each(["core", "whole"] as const)(
  "uses the relocated mechanics at the %s role commit",
  (layout) => {
    expect(existsSync(path.join(skill, "references/worker-mechanics.md"))).toBe(false);
    const result = serve(layout, mechanics);
    expect(result.code, result.stderr).toBe(0);
    expect(result.stdout).toBe(`# Common\n\n# Implementer\n\n${mechanics}`);
  }
);

test("prefers the relocated mechanics when both paths exist", () => {
  const result = serve("whole", mechanics, undefined, "Old fragment\n");
  expect(result.code, result.stderr).toBe(0);
  expect(result.stdout).toBe(`# Common\n\n# Implementer\n\n${mechanics}`);
});

test("can read the old mechanics path at a pinned commit", () => {
  const result = serve("whole", null, undefined, mechanics);
  expect(result.code, result.stderr).toBe(0);
  expect(result.stdout).toBe(`# Common\n\n# Implementer\n\n${mechanics}`);
});

test("does not fall back when the relocated mechanics request fails", () => {
  const result = serve("whole", null, "mechanics-http", mechanics);
  expect([result.code, result.stdout]).toEqual([1, ""]);
  expect(result.stderr).toContain("/prompts/interactive.md (HTTP 503)");
});

test.each([
  [null, "HTTP 404"],
  ["", "empty body"],
  ["\n\t \n", "blank body"],
  [`- for comment-only projects${comment}\n`, "no text for approve"],
])("does not print a brief with unavailable mechanics: %s", (fragment, why) => {
  const result = serve("core", fragment);
  expect(result.code).toBe(1);
  expect(result.stdout).toBe("");
  expect(result.stderr).toContain("interactive.md");
  expect(result.stderr).toContain(why);
});
