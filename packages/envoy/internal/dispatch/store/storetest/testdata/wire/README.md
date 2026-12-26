# Captured PostgreSQL wire

Each `.jsonl` file holds the bytes of one connection, as a real PostgreSQL server received and sent them.
`TestSentStatementsReadsTheCapturedWire` and `TestSentStatementsWireFixtures` (`sent_wire_test.go`) replay them through the recorder (`SentStatements`).
Each line is one write of the client (`"dir":"C"`) or one read of the server's answers (`"dir":"S"`), in the order the connection made them, with the bytes as hex.

## Where these came from

- They are byte-for-byte copies from cybermonklabs/legion#6930 at head `4c42c43c837a399c2f702f4770bcbf76a80c9db9`, `packages/envoy/internal/dispatch/store/storetest/testdata/wire/`, which its commit `d34572f1dfac` added.
- That pull request does not record the command that captured them: its tree holds no capture code, and the commit message names none.
- The bytes say how they were made: each startup packet names the user and database `legion_test` and the `application_name` `wire-capture`, and each server answered with `server_version` `18.7 (Debian 18.7-1.pgdg13+5)`.
- pgx is `github.com/jackc/pgx/v5 v5.13.0` in `packages/envoy/go.mod`, both at that head and at this branch's base.
- The data is synthetic: literals, `generate_series`, and the words and UUIDs of `sent_wire_test.go`.

## Capturing again

While `CAPTURE_PG_WIRE_DIR` names a directory, `captureWire` (`sent_wire_test.go`) captures each pool connection of a test that passes it to `SentStore`, as `TestSentStatementsEndsARoundTripAtEachSync` does.
Run from `packages/envoy`, against the test server that `DISPATCH_TEST_DATABASE_URL` names, with `PGAPPNAME=wire-capture`:
every exchange of a fixture row must name the `application_name` `wire-capture` (`TestSentStatementsReadsTheCapturedWire`), and `captureWire` sets none itself.

```sh
export CAPTURE_PG_WIRE_DIR="${TMPDIR:-/tmp}/wire-capture" PGAPPNAME=wire-capture
go test ./internal/dispatch/store/storetest -run '^TestSentStatementsEndsARoundTripAtEachSync$' -count=1 -v
go test ./internal/dispatch/store/storetest -run '^TestSentStatementsReadsTheCapturedWire$' -count=1 -v
```

The first command writes `<test>-<subtest>.<connection>.jsonl` for each connection (the subtest's name with its spaces as `_`), and `<test>-<subtest>.<connection>.trips.json` with the exchanges that the recorder read live.
The second command replays each capture in that directory, cut at every offset.
It fails unless the replay reads those exchanges again, with nothing that the recorder could not read and no incomplete message.
The comparison checks each statement's connection against its original exchange, then normalizes both identities on a copy so a capture from a later pool connection can replay in a fresh recorder.
A capture copied into this directory becomes a fixture only when it gets its own row in `TestSentStatementsReadsTheCapturedWire`, and `readWire` reads `<row name>.jsonl`, so the file is renamed to the row's name.
