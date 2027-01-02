import pathlib, shutil, sys

rules, tests, editor = (pathlib.Path(one) for one in sys.argv[1:4])
steps, into = editor / "src/steps", editor / "tests-window"

for name in ("carry", "own", "question", "side", "server"):
    shutil.copy(rules / f"{name}.ts", steps / f"{name}.ts")
known = {path.name for path in steps.glob("*.ts")}
for path in rules.glob("*.ts"):
    if path.name not in known | {"page.ts", "check.ts", "stock.ts"}:
        sys.exit(f"{path} is new: say in take.py whether the server needs it")

mine = {"carry.ts", "own.ts", "question.ts", "side.ts", "server.ts"}
for path in (tests / "zzlive").glob("*.ts"):
    if path.name not in mine:
        shutil.copy(path, into / "zzlive" / path.name)
common = (tests / "zzreal/common.js").read_text()
if '"../block-schema-fixture"' not in common:
    sys.exit("zzreal/common.js reads the block schema from another place")
(into / "zzreal/common.js").write_text(common.replace('"../block-schema-fixture"', '"../../tests/block-schema-fixture"'))

def patch(name, changes):
    text = (tests / name).read_text()
    for helper in ("block-schema-fixture", "dom-window", "marks-editor"):
        text = text.replace(f'from "./{helper}"', f'from "../tests/{helper}"')
    for old, new in changes:
        if text.count(old) != 1:
            sys.exit(f"{name} has {text.count(old)} times: {old}")
        text = text.replace(old, new)
    (into / name).write_text(text)

server = 'import { Server, type Verdict } from "./zzlive/server";'
window = 'import { compared as comparedWindows, isPad, padded, story } from "./window";'
patch("zz-live.test.ts", [
    (server, f"{server}\n{window}"),
    ("let start = startDoc(chars, 0) as PmNode", "let start = padded(startDoc(chars, 0) as PmNode, chars, Number(process.env.PADS ?? 0))"),
    ("const blocks = (d: PmNode) => { const b: { n: PmNode; pos: number }[] = []; d.descendants((n, pos) => { if (n.isTextblock)", "const blocks = (d: PmNode) => { const b: { n: PmNode; pos: number }[] = []; d.descendants((n, pos) => { if (isPad(n)) return false; if (n.isTextblock)"),
    ("async function run(seed: number, o: Opt, sum: Sum, kinds: Record<string, number>, why: Map<string, number>) {", "async function run(seed: number, o: Opt, sum: Sum, kinds: Record<string, number>, why: Map<string, number>) { story.of = `live ${JSON.stringify(o)} ${seed}`;"),
    ('console.log("seeds", JSON.stringify(bad));', 'console.log("seeds", JSON.stringify(bad)); comparedWindows();'),
])
patch("zz-pairs.test.ts", [
    (server, f'{server}\n{window}\nimport {{ Chars }} from "./zzreal/common.js";'),
    ("start = tr.doc; }", "start = tr.doc; } start = padded(start, new Chars(), Number(env.PADS ?? 0));"),
    ("doc.descendants((n, pos) => { if (n.isTextblock) blocks.push({ n, pos }); return !n.isTextblock; });\n  const put", "doc.descendants((n, pos) => { if (isPad(n)) return false; if (n.isTextblock) blocks.push({ n, pos }); return !n.isTextblock; });\n  const put"),
    ('rows(doc, 0); doc.descendants((n, pos) => { if (n.type.name === "bullet_list")', 'rows(doc, 0); { const core = doc.children.flatMap((n, i) => (isPad(n) ? [] : [i])), [a, b] = [core[0]!, core.at(-1)!]; parts.splice(0, parts.length, ...parts.filter(({ n }) => !isPad(n))); gaps.splice(0, gaps.length, ...gaps.filter(({ i }) => i === 0 || i === doc.childCount || (i >= a && i <= b + 1))); } doc.descendants((n, pos) => { if (isPad(n)) return false; if (n.type.name === "bullet_list")'),
    ("const lists: { n: PmNode; pos: number }[] = []; doc.descendants((n, pos) => { if (n.type.name", "const lists: { n: PmNode; pos: number }[] = []; doc.descendants((n, pos) => { if (isPad(n)) return false; if (n.type.name"),
    ("const guarded = async (acts: Edit[], stands?: Edit) => { try {", 'const guarded = async (acts: Edit[], stands?: Edit) => { story.of = `pairs ${env.DOC ?? "first"}${stands ? ` after ${stands.name}` : ""}: ${acts.map(({ name }) => name).join(" + ")}`; try {'),
    ('for (const b of all) if (new RegExp(env.B ?? "").test(b.name)) await guarded([a, b]);', 'for (const [j, b] of all.entries()) if ((j + i) % Number(env.EVERY ?? 1) === 0 && new RegExp(env.B ?? "").test(b.name)) await guarded([a, b]);'),
    ("console.log(JSON.stringify({ edits: all.length", "comparedWindows(); console.log(JSON.stringify({ edits: all.length"),
])
