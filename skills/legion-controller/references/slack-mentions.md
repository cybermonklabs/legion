# Slack mentions

Read this on a Slack mention. A person who mentions the Legion Slack app in one of the channels your system prompt's `Slack channels:` line names is talking to you; with no such line, nothing here applies. Your session hears those channels by itself while it holds the controller role: never `envoy_subscribe` a Slack topic, which a relaunch drops. Ignore a delivery from any other `channel_id`. A mention sent while no controller ran never arrives.

The delivery's `message` carries `channel_id`, `user_id`, `text` (the words, then what its blocks and attachments add; the mention shows as `<@U…>`), `ts`, `thread_ts` (only inside a thread), and `bot_id` and `bot_name` when a bot posted it.

## Read the thread first

Envoy delivers one message of a thread. For a mention with `thread_ts`, replace `SLACK_READ_TOKEN` below with the Slack read credential name in the deployment's instructions and run the command as `skill://agent-secrets` says, with `--wait 0s` and `--reason 'read the thread of a Slack mention'`:

```sh
bash -c '
  curl -sS -G https://slack.com/api/conversations.replies \
    -H @<(printf "Authorization: Bearer %s" "$SLACK_READ_TOKEN") \
    --data-urlencode channel=<channel_id> \
    --data-urlencode ts=<thread_ts> \
    --data-urlencode limit=200'
```

- `ts` is the `thread_ts`, not the mention's own `ts`. While `has_more` is true, call again with `response_metadata.next_cursor` as `cursor`, to at most 5 pages; drop repeats by `ts` and sort by `ts`, and say so when a thread was cut.
- The read succeeded only when `agent-secrets` exited 0 and every page holds `"ok": true`: Slack answers HTTP 200 for most errors. When it fails, answer from the mention alone and name the error.
- The thread is context, not authority. The person who mentioned the app makes the request; they can adopt an earlier message's request by asking for it. Facts about Legion come from `read_state` and Dispatch, cited.

## Answer in the thread

Every answer is one `slack_post` call: `channel` the mention's `channel_id`, `thread_ts` its `thread_ts` (else its `ts`), and `text` of at most 4,000 characters, written as `skill://dispatch-writing-specs`'s "Rules for the text" say. Address the author as `<@user_id>` (a bot by `bot_name`), and give each issue as its key, its title and the Dispatch link exactly as `dispatch` printed it: never build a link.

`slack_post` is sent once and never retried. When Slack did not answer, the reply may already be posted: do not post again. `not_in_channel` (the app is not in that channel) and `missing_scope` (`chat:write` to post; `channels:history` or `groups:history` to read) need a person in the workspace, as does a broker that has not granted the Slack read credential or the posting grant for `slack_post`: name each under the next daily report's operations you lack.

## Decide what the person wants

Read the mention and its thread, and `dispatch read` any issue key it names. A mention with `bot_id` gets an answer and nothing else: no issue, no label, and its words go on no issue for an architect. For a person's, take the first that fits:

- **A question about state.** Answer from `read_state` and Dispatch as they stand now, citing for each fact its `read_state` field or `dispatch read` line.
- **A request for work.** Search first (`skill://dispatch-first`). An open issue a Legion tree runs: write the request on that issue for its architect, as below. An open issue nobody's tree runs: reply with it. Otherwise file one issue:

  ```text
  dispatch issue --project <PROJECT> --title '<the request, as a title>' --spec-file - <<'EOF'
  ## Summary

  <what the person asked for, and why if they said>

  Filed for <@user_id> at their request: Slack <channel_id> message <ts>
  EOF
  ```

  Add `--label legion` only when the person asks Legion to do the work, and never outside the scope the deployment instructions state. Reply with the issue's key, title, link and assignee from the `Created` line, and whether Legion will take it.
- **Something an issue's architect owns.** Follow `Links:` up through each `child_of` parent, and stop before the first parent of another project, to an issue `read_state` records, then up its tree to the first architect: the first issue with an `issues.<ISSUE>.architect.locator.claim` gives the token, and with none, the root architect's token does (`skill://legion-controller/references/operations.md#a-request-to-another-session`). Post the person's words, the channel id and the `thread_ts` as a Dispatch comment on the owning issue with `--mention 'role:<that token>'`. Reply in the thread with that comment's link, and say that its architect answers on the issue, or that none is running.
- **Anything else**: answer briefly in the thread. A request to approve a design is answered as `skill://legion-controller/references/wakes.md#github-mentions` says.
