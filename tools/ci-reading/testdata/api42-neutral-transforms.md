# The neutral API42 conformance catalogue

`api42-neutral/` is the public derivative of the canonical API42 integration catalogue, revision 1.
`api42-neutralize.py` wrote it from the canonical bytes and a private mapping.
The mapping and the transform ledger stay private; this file describes what they change.

## Contents

- `api42-neutral/integration-catalogue-v1/` holds every file of the catalogue's directory: `catalogue.json`, its 531 case wrappers, its 14 schemas, the observation registries, the slice manifests and appendices, and every bound input.
- `api42-neutral/v48/spec48-body.md`, `api42-neutral/v48/verif47-body.md` and `api42-neutral/v47/reviewed/con-v42.md` are the three governing texts that `governing-sources.json` binds by byte digest.
  No other file outside the catalogue's directory is copied.
- `api42-neutral-manifest.json` lists every file of the tree, with its SHA-256, sorted by the UTF-8 bytes of its path.
- `api42-neutral-digest.txt` is `sha256:` and the SHA-256 of that manifest's RFC 8785 bytes, then one newline.

## What the mapping changes

Each change names one member and one exact location: a JSON Pointer to a string token of a valid JSON member, or a half-open byte span of the original bytes of any other member.
Every byte outside those locations is unchanged.
The mapping replaces only these values, with one stable value for each original:

| Class | What it replaces | Neutral form | Edits |
| --- | --- | --- | --- |
| Authority | The issue key of a private Dispatch document or comment reference | `ACME-1001` to `ACME-1017` | 260 |
| Document | The identifier of a referenced comment or ask | A version 5 UUID | 88 |
| Deployment | The private host of the Dispatch service | `dispatch.internal.example` | 8 |
| Deployment | The name of the operator | `the operator` | 1 |
| Deployment | Two GitHub App installation IDs | `770000001` and `770000002`, in the same order | 8 |

These values appear only in the appendices, the governing texts, two check-definition sources, `governing-sources.json`, `conformance-catalogue.schema.json`, `catalogue.json` and `legacy-examples-v5.json`.
No case input, expected answer, reason, item state, observation, count, time or charge changes.
The five malformed members keep their defects: three duplicate keys and two non-finite numbers.

`legacy-examples-v5.json` is `api-record-examples-json@v5` with one change: its `contract` reference takes the same neutral authority as the catalogue's references.
Its 7 valid and 22 invalid cases, their documents and their expected answers are unchanged.
The private proof compares it with the pinned v5 bytes.

## Bound digests

A changed member changes each digest that binds it.
The mapping names each such digest and the recipe that computes it from the transformed source: 143 file digests and 18 RFC 8785 digests of an EvidenceRef's `files` array.
Each recipe gives the original digest when it runs over the original bytes, so a deliberately wrong digest stays wrong.
41 files of the tree differ from the canonical tree.
A digest that a Markdown appendix or governing text quotes describes the original bytes, binds nothing and stays as written.

## Regeneration

The private route runs the neutralizer twice over the canonical bytes and compares the two trees, manifests and digests byte for byte.
`test_catalogue_neutral.NeutralCatalogueTests` checks this tree, its manifest and its digest with only these public files.
