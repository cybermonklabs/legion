import { pageDocument } from "./part4/packages/envoy/internal/dispatch/pmdoc/gen/page-documents.ts";
for (let n = 1; n <= Number(process.argv[2]); n++) console.log(JSON.stringify({ id: `page:${n}`, md: "", doc: pageDocument(Math.imul(n, 2654435761) >>> 0) }));
