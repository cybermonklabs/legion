# Dispatch's answers to the reader's document reads and writes

Captured on 2026-12-12 from Dispatch against the test document `retirement-capture-test.md` of
INFRA-8590 (dispatch://INFRA-8590/artifact/retirement-capture-test-md), with the `dispatch` CLI as
listener-retirement-reader.sh calls it:

- `doc-read-missing.out`: `dispatch doc-read --issue INFRA-8590 --artifact test-role-series.md`
  before any such document existed (exit 1; the refusal is on standard output).
- `doc-read-v1.out`: `dispatch doc-read --issue INFRA-8590 --artifact retirement-capture-test.md`
  after `dispatch artifact --issue INFRA-8590 --name retirement-capture-test.md --content-file -`
  made version 1 (exit 0).
- `artifact-force.out`: `dispatch artifact --issue INFRA-8590 --name retirement-capture-test.md
  --force --precondition-json '{"document":"<version 1's token>"}' --content-file -`, which wrote
  version 2 (exit 0).
- `artifact-stale.err`: the same upload naming version 1's token again once version 2 existed
  (exit 1).
- `doc-read-v2.out`: `dispatch doc-read` of version 2 (exit 0).

Dispatch refused (exit 2, "Dispatch stores this text under another spelling") a first upload whose
fence read ` ```json listener-retirement-record `: it stores a fence's info string as its language
alone. The reader so marks its records inside the JSON (`"record": "listener-retirement-series"`).

The reader's evidence files, captured the same day against the test file
`retirement-capture-input-test.jsonl` of INFRA-8590
(dispatch://INFRA-8590/artifact/retirement-capture-input-test-jsonl), whose bytes are
`file-part.jsonl`:

- `file-upload.out`: `dispatch artifact --issue INFRA-8590 --name retirement-capture-input-test.jsonl
  --path file-part.jsonl --summary '...'` (exit 0): a file, not a document, named by its slug, the
  name with each dot a hyphen.
- `file-read.out`: `dispatch doc-read --issue INFRA-8590 --artifact retirement-capture-input-test.jsonl`
  (exit 0): a three-line header, then the bytes. The token it prints is the bytes' sha256.
- `file-again.out`: the same upload again, without `--force` (exit 2, on standard output): Dispatch
  refuses a name a file already holds. The session id in it is replaced with zeros.
