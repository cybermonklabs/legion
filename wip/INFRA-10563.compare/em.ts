import { emphasisDocument } from "./compare/packages/proof-editor/scripts/markdown-texts.ts";
for (let n = 1; n <= Number(process.argv[2]); n++) console.log(JSON.stringify({ id: `emphasis:${n}`, md: emphasisDocument(n * 7919) }));
