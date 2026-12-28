/** @stack real: map browser CPU samples on the unchanged one-MiB timing fixture. */
import { readFileSync, writeFileSync } from "node:fs";
import { SourceMap } from "node:module";
import { basename, join } from "node:path";

import { MARKDOWN_FORMATTED_BYTES } from "../web/src/features/artifacts/file-bounds";
import { createIssue, createProject } from "./api";
import { filePage, generatedText, measureDraw, versionPath } from "./file-kinds";
import { test } from "./test";
import { withAlice } from "./users";

test("attribute main-thread time on the exact Markdown timing fixture", async ({ browser }, testInfo) => {
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Markdown CPU profile" });
  const file = await generatedText(testInfo, issue.key, "bound.md", MARKDOWN_FORMATTED_BYTES);
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.slug));
    const client = await page.context().newCDPSession(page);
    await client.send("Profiler.enable");
    await client.send("Profiler.setSamplingInterval", { interval: 1000 });
    await client.send("Profiler.start");
    try {
      console.log(`MARKDOWN_PROFILE_DRAW_MS=${await measureDraw(page, versionPath(file))}`);
    } finally {
      const { profile } = await client.send("Profiler.stop");
      writeFileSync(testInfo.outputPath("markdown.cpuprofile"), JSON.stringify(profile));
      const self = new Map<number, number>();
      profile.samples?.forEach((id, i) => self.set(id, (self.get(id) ?? 0) + (profile.timeDeltas?.[i] ?? 0)));
      const names = new Map(profile.nodes.map((node) => [node.id, node.callFrame]));
      const parents = new Map<number, number>();
      for (const node of profile.nodes) for (const child of node.children ?? []) parents.set(child, node.id);
      const maps = new Map<string, SourceMap>();
      function frame(id: number): string {
        const f = names.get(id);
        if (f === undefined) return `missing:${id}`;
        const path = f.url === "" ? "" : basename(new URL(f.url).pathname);
        if (!path.endsWith(".js") || f.lineNumber < 0) return `${f.functionName} ${f.url}:${f.lineNumber}:${f.columnNumber}`;
        let source = maps.get(path);
        if (!source) {
          try {
            source = new SourceMap(JSON.parse(readFileSync(join("web/dist/source-maps", `${path}.map`), "utf8")));
            maps.set(path, source);
          } catch {
            return `${f.functionName} ${path}:${f.lineNumber + 1}:${f.columnNumber + 1} (no map)`;
          }
        }
        const mapped = source.findEntry(f.lineNumber, f.columnNumber);
        if (!("originalSource" in mapped)) return `${f.functionName} ${path}:${f.lineNumber + 1}:${f.columnNumber + 1} (no entry)`;
        return `${mapped.name ?? f.functionName} ${mapped.originalSource}:${mapped.originalLine + 1}:${mapped.originalColumn + 1} (${path}:${f.lineNumber + 1}:${f.columnNumber + 1})`;
      }
      if (self.size === 0) throw new Error("no main-thread profile samples");
      for (const [id, micros] of [...self].sort((a, b) => b[1] - a[1]).slice(0, 20)) {
        const stack: string[] = [frame(id)];
        for (let up = parents.get(id); up !== undefined && stack.length < 7; up = parents.get(up)) stack.push(frame(up));
        console.log(`MARKDOWN_PROFILE ${Math.round(micros / 1000)}ms ${stack.join(" <- ")}`);
      }
    }
  });
});
