import sys
p=sys.argv[1]; s=open(p).read()
a='''let scratch: string;
'''; assert s.count(a)==1
a='''const against = (editor: string) =>'''; assert s.count(a)==1
s=s.replace(a,'''function changed(name: string, run: string[], out: string, change: string): string {
  const program = join(scratch, name);
  writeFileSync(
    program,
    `#!/usr/bin/env bun
import { readFileSync, writeFileSync } from "node:fs";
const args = process.argv.slice(2);
const { exitCode } = Bun.spawnSync([...${JSON.stringify(run)}, ...args], { stdio: ["inherit", "inherit", "inherit"] });
if (exitCode !== 0) process.exit(exitCode);
const out = ${out};
const without = (node) => ({ ...node, content: node.content?.filter(({ type, content }) => type !== "paragraph" || !/^\\\\[x\\\\]: /.test(content?.[0]?.text ?? "")).map(without) });
const change = ${change};
const rows = readFileSync(out, "utf8").split("\\\\n").filter(Boolean);
writeFileSync(out, rows.map((row) => JSON.stringify(change(JSON.parse(row))) + "\\\\n").join(""));
`
  );
  chmodSync(program, 0o755);
  return program;
}

const changedServer = (name: string, change: string) =>
  changed(name, [join(base, "pmdoc.test")], "process.env.PMDOC_DIFF_OUT", change);

'''+a)
a='''function compare(name: string, headEditor: string, ...args: string[]) {'''; assert s.count(a)==1
b='''test(
  "a text that Dispatch refuses for the content of its ask counts as refused",'''; assert s.count(b)==1
s=s.replace(b,'''test(
  "a server's reader that drops a link definition that nothing uses fails on new texts alone",
  () => {
    const drops = changedServer(
      "server-drops-a-definition",
      "(row) => ({ ...row, stored: row.stored && without(row.stored) })"
    );
    const { exitCode, out } = compare("server-drops", right, ...formsAlone(drops));
    expect(out).toMatch(/^NEW reading: .*, the shortest ".*\\[x\\]: \\w/m);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "a server's writer that writes nested empty bullets as a rule fails on new texts alone",
  () => {
    const rules = changedServer(
      "server-writes-a-rule",
      "(row) => ({ ...row, render: row.render?.replace(/^- *\\\\n {2}- *\\\\n {4}- *$/m, '- - -') })"
    );
    const { exitCode, out } = compare("server-rule", right, ...formsAlone(rules));
    expect(out).toMatch(/^NEW server's text: .*, the shortest "-\\\\n {2}-\\\\n {4}[-*]/m);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "an editor's reader that drops a link definition that nothing uses fails on new texts alone",
  () => {
    const drops = join(scratch, "editor-drops-a-definition");
    cpSync(right, drops, { recursive: true, dereference: true });
    chmodSync(join(drops, "gen"), 0o755);
    rmSync(join(drops, "gen", "editor.js"));
    const program = changed(
      "editor-drops.js",
      [process.execPath, join(right, "gen", "editor.js")],
      'args.filter((arg) => !arg.startsWith("--"))[1]',
      "(row) => (row.md?.pm ? { ...row, md: { ...row.md, pm: without(row.md.pm) } } : row)"
    );
    copyFileSync(program, join(drops, "gen", "editor.js"));
    const { exitCode, out } = compare("editor-drops", drops, ...formsAlone());
    expect(out).toMatch(/^NEW reading: .*, the shortest ".*\\[x\\]: \\w/m);
    expect(exitCode).toBe(1);
  },
  limit
);

'''+b)
s=s.replace('''const shortestNew =''','''const formsAlone = (headTest = join(base, "pmdoc.test")) => [
  ...["--head-test", headTest, "--corpus", "/dev/null", "--generated", "400"],
  ...against(right),
];
const shortestNew =''')
open(p,'w').write(s)
