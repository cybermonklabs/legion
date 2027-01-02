# Commands of the conversation tree

`--under` names the node your words stand under: `dispatch://KEY` for the top of the tree, `dispatch://KEY/comment/<id>` for a post, `dispatch://KEY/ask/<id>` for an ask and its answer, `dispatch://requirement/<uuid>` or `dispatch://check/<uuid>` for a statement or check. A statement never goes under another statement.
`--responds-to` names a post or an ask, never a statement or check. Without `--under`, the new post or ask stands beside the one it names, under the same node, after it and its replies.

These commands need an installed `dispatch` and a server that have the conversation tree. Where `dispatch requirement --help` or the tree read is refused, write the spec in documents, as the skill says.

| To | Run |
| --- | --- |
| Read the tree | `dispatch read --issue KEY --view conversation` |
| Ask | `dispatch ask --issue KEY (--under REF \| --responds-to REF) --question Q [--option "<label>: <description>"]...` |
| Reply to a person's post or answer | `dispatch comment --responds-to REF --body B`, with their post or the ask they answered as REF |
| Write a note on a statement or check | `dispatch comment --issue KEY --under REF --body B`, with the statement or check as REF |
| Propose a statement, with its first check | `dispatch requirement --issue KEY --under REF --text T [--informed-by REF]... --check-text SHOWS (--check-run COMMAND \| --check-ci-check JOB) --check-surface browser\|cli\|api --check-negative-control FAULT [--check-when after_merge]` |
| Propose a further check | `dispatch check --issue KEY --serves REF [--under REF] --text SHOWS (--run COMMAND \| --ci-check JOB) --surface browser\|cli\|api --negative-control FAULT [--when after_merge]` |
| Change your statement or check | `dispatch requirement --issue KEY --node REF --revision N` with the new `--text`, `--informed-by` list or `--under`; `dispatch check` the same way but with no `--informed-by`, also with a new field such as `--negative-control`. Any change but a new `--informed-by` list puts an accepted one back to waiting for the person |
| Take back your statement that the person never accepted, with its checks | `dispatch check --issue KEY --node REF --delete` for each of its checks, then `dispatch requirement --issue KEY --node REF --delete`. Dispatch refuses to delete a node the person ever accepted, and a statement while a check serves it alone: when the person accepted one of its checks, ask under the statement whether they reject it |
| Request the one approval | `dispatch request-approval --issue KEY --summary S` |
| Close your own open ask | `dispatch resolve-ask --ask <id> --kind resolved --reason R` |
| Reword your own open ask | `dispatch edit-ask --ask <id> --question Q [--option "<label>: <description>"]...`; the options you give replace all the old ones, and an answered or closed ask refuses it |

Choose between `--run` and `--ci-check`, or `--check-run` and `--check-ci-check`, by the rule "Let CI prove each `before_merge` check it can" in `skill://dispatch-writing-specs`.
Name with `--informed-by` each other answer or post that also informed a statement.
Give `--revision` as your last read or write printed it; on 409 `NODE_CHANGED`, read the tree again.
