# engine-limits-timing/run.sh

Time c-engine-limits' browser readings with a generated document at the 1 MiB limit.

```sh
DISPATCH_E2E_PG_BIN=<PostgreSQL 18 bin directory> ENGINE_LIMITS_SAMPLES=20 \
  scripts/e2e/engine-limits-timing/run.sh
```

The script copies `engine-limits-timing.e2e.ts` into `packages/dispatch/e2e/`, runs that row alone in the `chromium` project with one worker and no retries, and removes the copy.
The row never joins the browser suite.
`ENGINE_LIMITS_CHECKOUT` names another checkout to run it in, such as the baseline commit's; that checkout's e2e helpers must export what the row imports.
Arguments after the script go to Playwright.

## What it measures

One issue holds a spec of headings and long prose paragraphs, generated to at most 1,048,576 bytes.
Prose reaches the byte limit within the server's element cap, where a mebibyte of tables is refused.
Alice has a comment thread on the issue in her Inbox, and a live session's replay holds an assistant turn of the spec's first 200,000 bytes.

Each of the three pages is read `ENGINE_LIMITS_SAMPLES` times (default 20) cold, as a new context's first load, and as many times warm, as a reload in that context.
Each reading is the page clock's time from the navigation's start to the first screen: the issue page's document carrying its drawn mark, the Inbox's first row, and the live view's assistant turn.

A press is timed from its keydown to the frame after its change is in the page: a character typed into the document, a row's selection to its reading pane, and a character typed into the live view's composer.
A person's Send in the live view is timed to the listener's receipt of the message, and a frame the session publishes is timed until its text is drawn.

The row asserts no bound.
It records every sample and the 90th percentiles by nearest rank, a missing sample counted slowest, in the attachment `engine-limits-timing.json` and in one `ENGINE_LIMITS_TIMING` log line.
