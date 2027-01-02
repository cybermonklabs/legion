import { formDocument, markdownForms } from "/legion/scratch/tmp/impl/part4/packages/proof-editor/scripts/markdown-forms.ts";
const each = Number(process.argv[2]);
let n = 0;
for (const form of Object.keys(markdownForms)) for (let i = 0; i < each; i++) console.log(JSON.stringify({ id: `${form}#${i}`, md: formDocument(form, Number(Bun.hash.crc32(String(++n)))) }));
