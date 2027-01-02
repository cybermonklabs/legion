
const losesItsDefinition = (md: string) => md.replace(/^([ >]*)\[x\]: \S$/m, "$1");
const readsAsRule = (md: string) => md.replace(/^- ?\n {2}- ?\n {4}[-*] ?$/m, "- - -");

function serverThat(name: string, reads: (md: string) => string, writes: (md: string) => string) {
  const path = join(scratch, name);
  writeFileSync(
    `${path}.ts`,
    `import { readFileSync, writeFileSync } from "node:fs";
const reads = ${reads};
const writes = ${writes};
const { PMDOC_DIFF_CORPUS: corpus = "", PMDOC_DIFF_ENGINE: engine = "", PMDOC_DIFF_OUT: out = "" } = process.env;
const rows = (path) => readFileSync(path, "utf8").split("\\n").filter(Boolean).map((line) => JSON.parse(line));
const save = (path, all) => writeFileSync(path, all.map((row) => JSON.stringify(row) + "\\n").join(""));
function dump(texts, engine, out) {
  save(out + ".texts", texts.map((text) => ({ ...text, md: reads(text.md) })));
  const env = { ...process.env, PMDOC_DIFF_CORPUS: out + ".texts", PMDOC_DIFF_ENGINE: engine, PMDOC_DIFF_OUT: out };
  const { exitCode } = Bun.spawnSync([${JSON.stringify(join(base, "pmdoc.test"))}, ...process.argv.slice(2)], { env, stdout: "inherit", stderr: "inherit" });
  if (exitCode !== 0) process.exit(exitCode);
  return rows(out);
}
const answers = dump(rows(corpus), engine, out);
const changed = answers.filter(({ render }) => render && writes(render) !== render);
if (changed.length > 0) {
  save(out + ".none", changed.map(({ id }) => ({ id, md: null })));
  const again = dump(changed.map(({ id, render }) => ({ id, md: writes(render) })), out + ".none", out + ".again");
  for (const [index, row] of changed.entries()) {
    row.render = writes(row.render);
    row.render_stored = again[index].stored;
  }
  save(out, answers);
}
`
  );
  writeFileSync(path, `#!/usr/bin/env bash\nexec bun "${path}.ts" "$@"\n`);
  chmodSync(path, 0o755);
  return path;
}

const asItIs = (md: string) => md;

test(
  "a server that drops a definition that nothing uses fails on new texts alone",
  () => {
    const drops = serverThat("drops-a-definition", losesItsDefinition, asItIs);
    const { exitCode, out } = compare(
      "server-drops",
      right,
      ...["--head-test", drops, "--generated", "64"],
      ...against(right)
    );
    expect(out).toMatch(/^NEW reading: \d+ texts?, the shortest ".*\[x\]: /m);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "a server that writes nested empty bullets as a rule fails on new texts alone",
  () => {
    const writes = serverThat("writes-a-rule", asItIs, readsAsRule);
    const { exitCode, out } = compare(
      "server-writes",
      right,
      ...["--head-test", writes, "--generated", "208"],
      ...against(right)
    );
    expect(out).toMatch(/^NEW server's text: \d+ texts?, the shortest ".*-\\n {2}-\\n {4}[-*]/m);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "an editor that drops a definition that nothing uses fails on new texts alone",
  () => {
    const drops = join(scratch, "editor-drops-a-definition");
    cpSync(right, drops, { recursive: true, dereference: true });
    chmodSync(join(drops, "gen"), 0o755);
    rmSync(join(drops, "gen", "editor.js"));
    writeFileSync(
      join(drops, "gen", "editor.js"),
      `import { readFileSync, writeFileSync } from "node:fs";
const reads = ${losesItsDefinition};
const args = process.argv.slice(2);
const [texts, out] = args.filter((arg) => !arg.startsWith("--"));
const rows = readFileSync(texts, "utf8").split("\\n").filter(Boolean).map((line) => JSON.parse(line));
const changed = rows.map((row) => ({ ...row, md: row.md && reads(row.md), render: row.render && reads(row.render) }));
writeFileSync(out + ".texts", changed.map((row) => JSON.stringify(row) + "\\n").join(""));
const own = args.map((arg) => (arg === texts ? out + ".texts" : arg));
process.exit(Bun.spawnSync([process.execPath, ${JSON.stringify(join(right, "gen", "editor.js"))}, ...own], { stderr: "inherit" }).exitCode);
`
    );
    const { exitCode, out } = compare(
      "editor-drops",
      drops,
      ...["--generated", "64"],
      ...against(right)
    );
    expect(out).toMatch(/^NEW reading: \d+ texts?, the shortest ".*\[x\]: /m);
    expect(exitCode).toBe(1);
  },
  limit
);
