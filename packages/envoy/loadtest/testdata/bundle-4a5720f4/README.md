# A replay bundle of the shape replay-fetch wrote at 4a5720f4

`TestABundleOfTheOldShapeStillDecodes` reads this bundle with the build under test, reconstructs it
again from its `raw/` cache, and holds what this build makes to what `loadgen` built at 4a5720f4 made.

## What is here

- `raw/` is replay-fetch's cache of production's answers (`issues.json`, `events/<key>/0.json`,
  `artifacts/<key>.json`, `versions/<id>/<n>.json`, `blocks/<id>.json`): the input. They are answers of
  `/api/v1`; the test puts their rows in the lists and documents of `/api/v2` before it reconstructs.
- `state.json`, `window.jsonl`, `roster.json`, `docs/` and `bundle.meta.json` are the bundle that
  `loadgen` built at 4a5720f4 wrote from that cache, offline (every answer cached, no request
  sent): the expected output.

## How it was made

1. The capture, on 2026-12-02 from the issue pod, with a `loadgen` built from
   `git archive 4a5720f4 packages/envoy` (not the working copy) and the pod's Dispatch credential:

   ```sh
   DISPATCH_URL=$DISPATCH_URL DISPATCH_TOKEN_FILE=$DISPATCH_TOKEN_FILE \
     loadgen replay-fetch -project <project> -at 2026-12-01T21:03:00Z -until 2026-12-01T21:08:00Z -out <dir>
   ```

   The window is [2026-12-01T21:03:00Z, 2026-12-01T21:08:00Z), five minutes with ten writes: three
   document versions, an ask answered, an ask opened and five comments. The capture held 21 issues
   and 173 cached answers. Its sha256, the sha256 of the manifest
   `find raw -type f | LC_ALL=C sort | xargs sha256sum` taken in the capture's directory, is
   `9aa7182cf1f0d693cd3bd9d870a60343832cdd9a7b034a1a636c021810375d31`. The raw capture is not kept: it
   held production's text.

2. The reduction. Five issues were kept, the two the window writes to among them, renumbered
   `ACME-1` to `ACME-5`. The two long logs were cut to the window's events, every `issue.*` event,
   the threads and asks the window names, and a few others of each kind (a deleted comment, an edited
   one, anchored ones, resolved typed ask blocks, an approval); each issue's log is one page
   (`events/<key>/0.json`, fewer than 200 events, so the fetch reads no second page). The artifact
   listings keep the documents those events name.

3. The replacement. Every text (titles, bodies, markdown, questions, options, labels, names,
   reasons, diffs, session titles) is made-up text of the same byte length: letters and digits
   replaced, whitespace and ASCII punctuation kept, so lines, markdown marks and every block's byte
   range stay; a typed ask block's directive keeps its name, its `#id` and its `kind`, `urgency`,
   `multiple` and `state`. Every project key is `ACME` and every issue key `ACME-<n>`; every
   person's login is `person-<n>@example.invalid`; every session id is
   `5e550000-0000-4000-8000-<n>`; every host, machine, working directory, tmux pane and session title
   of an actor's origin is a placeholder. The ids of documents, comments, asks and blocks are the
   capture's own.

4. The expected output: `loadgen` built at 4a5720f4 ran `replay-fetch -project ACME` over the reduced
   cache alone, with `DISPATCH_URL` an address nothing listens on, and sent no request (its log:
   `requests: 0 GETs sent this run`).
