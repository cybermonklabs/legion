const [from, to] = process.argv.slice(2);
const s = await Bun.file(from).text();
const a = s.indexOf("= {", s.indexOf("const STORED")) + 2, b = s.indexOf("\n};", a) + 2;
const o = eval("(" + s.slice(a, b) + ")");
const rows = Object.entries(o).map(([rule, texts]: any) => `  ${JSON.stringify(rule)}: [\n${texts.map((t: any) => "    " + JSON.stringify(t)).join(",\n")}\n  ]`);
await Bun.write(to, `{\n${rows.join(",\n")}\n}\n`);
