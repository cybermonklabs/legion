# Fork contributions: the journal

The commands of each journal unit of `skill://legion-controller/references/fork-contributions-bounds.md#units-and-spacing`, with the form of every GitHub read and write of the route.
`<repo>` is the brief's repository, `<owner>/<name>`, `<n>` a pull request and `<report>` the report issue.

The journal of each unit:

1. `legion gh-journal open --unit <id> --session <your session id> --trigger <startup|tick|event> --producer "pi-legion@<version>"`, with `--subject <repo>#<n>` for one pull request's work, and `--reconcile <list unit>` for such a unit of a reconcile.
   `<id>` is a new UUID, or an event's id where it holds only letters, digits, `.`, `_` and `-`, so `open` refuses a redelivery.
   `<version>` is `.version` of the `package.json` of the plugin whose `dist/skills/` holds this skill.

2. Publish: `dispatch doc-read --issue '<report>' --artifact fork-route-journal-<YYYY-MM-DD>.jsonl` (the UTC day) prints the day's lines and token.
   Append each line of the file `legion gh-journal path --unit <id>` names that the day's file lacks, and upload it: `dispatch artifact --issue '<report>' --name fork-route-journal-<YYYY-MM-DD>.jsonl --path <file> --force --precondition-json '{"document":"<token>"}'`, neither flag on the day's first upload.
   On a refused token, read and upload again.

3. Register: upload the file `legion gh-journal path --unit <id>` names as a file of its own: `dispatch artifact --issue '<report>' --name fork-route-unit-<id>.jsonl --path <that file>`.
   At this step, that file holds only the `unit_open` line of step 1.
   Its version 1 is the unit's registration.
   Upload it once, and never with `--force`, so that no later version replaces it or adds a line to it.
   Keep step 2 first: after a crash, the spacing of the next start finds the unit only in the day's file.
   Wait until step 2 and this upload both succeed before any GitHub request of the unit.
   If either upload fails, take step 6, then stop without making any GitHub request for this unit.
   After a unit's first request, upload no registration of it.

4. Read with your own `gh`: `LEGION_GH_JOURNAL_UNIT=<id> gh api …`.

5. Write with `GITHUB_WRITE`, narrowed to `<repo>`.
   Read `skill://agent-secrets` and use the run form that `agent-secrets --help` gives.
   Inside that grant, pass the header through file descriptor 3, never through an argument or a regular file:

   ```sh
   legion gh-journal curl --unit <id> -- -sS -H @/dev/fd/3 -X <method> [--json @<body file>] https://api.github.com/<route> 3<<EOF
   Authorization: Bearer $token
   EOF
   ```

   Read `$token` inside the granted command, as `skill://agent-secrets` says.
   For approval calls alone, add `--include`.
   Capture stdout in a mode-0600 scratch file.
   Split the included HTTP headers from the body before reading either.
   Accept CRLF or LF separators and skip proxy CONNECT and interim header blocks.
   Use only the final response's `Date`, converted to UTC, as the exact approval time.
   A missing or invalid final `Date` means unknown time, even if an earlier block has a date.
   Record the time as `skill://legion-controller/references/fork-contributions-record.md#the-lines` says.
   On recovery, preserve a retained date or apply that reference's explicit jobs-created upper bound.
   Pass no `-D` or `--dump-header`: the recorder owns its header FIFO.
   Leave comments and reviews without `--include`.

6. `legion gh-journal close --unit <id>`, then publish.

Each registration file and each version of each day's file stays at least 14 days.
Delete none of them.
