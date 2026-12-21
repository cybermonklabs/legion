# Instruction analysis

Run `python3 tools/instruction-analysis/instruction_analysis.py --help` for the command list.
Each command has its own `--help`.

Run `bazel test //tools/instruction-analysis:unittest_test` from the repository root to test the tool with synthetic data.
Do not put live input or output in this checkout.

## Check claims against tool results

Run `instruction_analysis.py claims --start <UTC time> --end <UTC time> --transcript-store <events.jsonl> --legion-postgres <events.jsonl> --words <words.jsonl> --out-dir <new directory>`.
The start time is included and the end time is not.
Include earlier tool results for sessions that continue into the window.

Both event exports are newline-delimited JSON sorted by `(host, session_id, seq)`.
Export each session from only one source.
Each row has `host`, `session_id`, `seq`, `raw_line`, `ts`, and `kind`.
Set `kind` to `assistant` for agent prose or `tool_result` for a completed tool response, with `text` in both cases.
Tool results may also have `command`, integer `exit_code`, and Boolean `is_error`; a command still running has no completed exit code.
An export that omits raw command text can provide `tool`, a `category` such as `test` or `build`, and `command_digest`, the lowercase hexadecimal SHA-256 of the exact command text.
An optional `count_metric` identifies the noun a command counts when the output is just a number.
Set `kind` to `dispatch` and give the numeric `event_id` for a Dispatch event delivered to the session.
Use a `session` row for a session with no checkable turns.

`--words` reads the owner words export and its adjacent `pull-receipt.json`, which must attest that the Dispatch and typed-message sources were read.
With no pull export, use `--dispatch-events <events.jsonl> --owner-id <actor ID>` instead.
The fallback reads Dispatch comments and ask answers from the exact owner identity, excluding writes made through an agent session or token.
Only a subsequent delivery to the session can count as a Dispatch correction.
The report marks this fallback's corrected share as Dispatch-only; it does not count typed corrections.

The command recognizes explicit success assertions and count statements, and checks sums and arithmetic on recorded counts.
It does not treat a claim it cannot compare as a contradiction.
`claims.jsonl` lists flags with their source locations and correction references, without transcript text.
`summary.json` gives the count and corrected share per kind and overall, along with source coverage and the number of claims that had comparable evidence.
A missing source is `UNKNOWN`, and a share with no denominator is `null`.
