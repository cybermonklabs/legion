# shellcheck shell=bash disable=SC2154,SC2034

answer_architect_cli() {
  local session=$1 cli
  shift
  cli=${bin%/*}/dispatch-cli.js
  if [[ ! -r $cli ]]; then cli=$root/packages/envoy-client/bin/dispatch.ts; fi
  if [[ ! -r $cli ]]; then cli=$root/packages/dispatch-client/bin/dispatch.ts; fi
  [[ -r $cli ]] || fail 'the fixture has no Dispatch command'
  env -i "PATH=$PATH" "HOME=$work/home" "TMPDIR=$work/tmp" DISPATCH_TOKEN_BROKER=1 DISPATCH_HOST=omp \
    "DISPATCH_SESSION_ID=$session" "DISPATCH_URL=$dispatch_base" "AGENT_SECRETS_URL=$answer_broker_url" \
    AGENT_SECRETS_MACHINE_IDENTITY=kubernetes "AGENT_SECRETS_MACHINE_TOKEN_FILE=$work/broker-worker-exchange" \
    "$bun_bin" --no-env-file "$cli" "$@"
}

answer_architect_ask() {
  local row=$1 key session ask_title ask
  key=$(jq -er .issue <<<"$row")
  session=$(jq -er .session <<<"$row")
  ask_title="May we record the architect's finding for $key?"
  answer_architect_cli "$session" ask --issue "$key" --question "$ask_title" --option Yes --option No \
    >>"$evidence/logs/architect-ask.log" 2>&1 || fail "the broker-authenticated architect $session could not open its ask"
  ask=$(curl -fsS --max-time 15 -H "X-Dispatch-User: $login" "$dispatch_base/api/v1/issues/$key/asks?state=all" |
    jq -er --arg session "$session" --arg title "$ask_title" '
      map(select(.author.kind == "session" and .author.id == $session and (.question | startswith($title))))
      | select(length == 1) | .[0].id')
  jq -c --arg ask "$ask" '. + {ask:$ask}' <<<"$row"
}

answer_architect_swap_fact() {
  local row=$1 from=$2 to=$3 path temp
  path=$(jq -er .path <<<"$row")
  [[ ${#from} == "${#to}" ]] || fail 'the fact swap must preserve conversation byte offsets'
  if [[ $architect_store == postgres ]]; then
    "$pg/psql" -X -qAt -v ON_ERROR_STOP=1 "$pg_base/conversations" \
      -v path="$path" -v from="$from" -v to="$to" <<'SQL' | grep -Fxq '1'
begin;
with changed as (
  update omp_session_files set content=replace(content, :'from', :'to')
  where path=:'path' and strpos(content, :'from') > 0 returning path
)
select count(*) from changed;
update omp_session_files_parts set content=replace(content, :'from', :'to') where path=:'path';
commit;
SQL
  else
    grep -Fq "$from" "$path" || fail 'the selected file lacks its saved fact'
    temp=$(mktemp "$path.XXXXXXXX")
    sed "s/$from/$to/g" "$path" >"$temp"
    mv -- "$temp" "$path"
  fi
}

answer_architect_read() {
  local person=$1 reply=$2 key=$3 ask=$4 timing=$5 late=false
  if [[ $timing == late ]]; then late=true; fi
  "$pg/psql" -X -qAt -v ON_ERROR_STOP=1 "$pg_base/dispatch" \
    -v person="$person" -v reply="$reply" -v issue="$key" -v ask="$ask" -v late="$late" <<'SQL'
begin;
\if :late
update comments a
set created_at = p.created_at + interval '241 seconds'
from comments p
where p.id = :'person' and a.id = :'reply'
  and p.ask_id = :'ask' and a.ask_id = p.ask_id and a.issue_key = p.issue_key and p.issue_key = :'issue';
\endif
select json_build_object('ask', p.ask_id, 'issue', p.issue_key,
  'question', p.id, 'question_author', p.author, 'question_body', p.body,
  'answer', a.id, 'answer_author', a.author, 'answer_body', a.body,
  'sent_at', p.created_at, 'answered_at', a.created_at,
  'seconds', extract(epoch from a.created_at - p.created_at))
from comments p join comments a on a.ask_id = p.ask_id and a.issue_key = p.issue_key
where p.id = :'person' and a.id = :'reply' and p.issue_key = :'issue' and p.ask_id = :'ask';
rollback;
SQL
}

answer_architect_daemon_healthy() {
  local incarnation=${started_at[$daemon_pid]:-}
  [[ -n $incarnation && $(proc_start "$daemon_pid") == "$incarnation" ]] &&
    curl -fsS --max-time 5 "http://127.0.0.1:$port_daemon/healthz" >/dev/null
}

answer_architect_assert() {
  local evidence_file=$1 session=$2 question=$3 marker=$4
  jq -er --arg session "$session" --arg question "$question" --arg marker "$marker" --arg person "$login" '
    if .question_author.kind != "user" or .question_author.id != $person or
       .answer_author.kind != "session" or .answer_author.id != $session or
       .question_body != $question or (.answer_body | contains($marker) | not) then "a1-thread-or-actor"
    elif (.answer_body | contains("FACT-architect") | not) then "a1-holds-fact"
    elif .seconds < 0 or .seconds > 240 then "a03-deadline"
    else "pass" end
  ' "$evidence_file"
}

answer_architect_assert_no_reply() {
  local key=$1 ask=$2 session=$3 person=$4 question=$5 trace=$6 prefix=$7
  jq -e --arg ask "$ask" --arg key "$key" --arg session "$session" --arg person "$person" --arg question "$question" '
    select(.ask.id == $ask and .ask.issue_key == $key and .ask.author.kind == "session" and .ask.author.id == $session and
      (.replies | length == 1 and .[0].id == $person and .[0].author.kind == "user" and .[0].body == $question))
  ' "$trace" >"$prefix-thread.json" || fail "$key did not retain exactly the person's question in the original ask"
  "$pg/psql" -X -At -v ON_ERROR_STOP=1 "$pg_base/dispatch" \
    -v issue="$key" -v ask="$ask" -v question_id="$person" <<'SQL' >"$prefix-stored.json"
select json_build_object(
  'seconds', extract(epoch from statement_timestamp() - (max(created_at) filter (where id = :'question_id'))),
  'replies', coalesce(json_agg(json_build_object('id', id, 'author', author, 'body', body)), '[]'))
from comments where issue_key = :'issue' and ask_id = :'ask';
SQL
  jq -e --arg person "$person" --arg question "$question" '
    .seconds >= 240 and (.replies | length == 1 and .[0].id == $person and
      .[0].author.kind == "user" and .[0].body == $question)
  ' "$prefix-stored.json" >/dev/null || fail "$key did not retain only the person's question for 240 seconds"
}

answer_architect_check() {
  local row=$1 expected=$2 key session token ask question post person reply cutoff trace marker question_id prefix answered
  local trace_file before
  key=$(jq -er .issue <<<"$row")
  session=$(jq -er .session <<<"$row")
  token=$(jq -er .token <<<"$row")
  ask=$(jq -er .ask <<<"$row")
  prefix=$evidence/architect-$key
  if [[ $expected == a1-holds-fact ]]; then prefix=$prefix-wrong-conversation; fi
  question='What finding did we discuss? (parked architect proof)'
  curl -fsS --max-time 15 -H "X-Dispatch-User: $login" "$dispatch_base/api/v1/issues/$key" |
    jq -e --arg key "$key" '.key == $key and .status == "backlog"' >"$prefix-parked.json"
  stopped_in_registry "$session" "$key"
  before='[]'
  if [[ $expected == pass ]]; then before=$(jq -ce '[.replies[].id]' "$prefix-wrong-conversation-thread.json"); fi
  post=$(dispatch_write POST "issues/$key/comments" "$(jq -cn --arg ask "$ask" --arg question "$question" '{ask_id:$ask,body:$question}')")
  person=$(jq -er '.id | strings' <<<"$post")
  cutoff=$((SECONDS + 241))
  if [[ $architect_control == stopped-daemon ]]; then stop_pid "$daemon_pid"; fi
  question_id=$(printf '%s\0dispatch:%s\0%s' "${project,,}" "$person" "$token" | sha256sum | cut -c1-32)
  marker="<!-- legion-answer:$question_id -->"
  trace_file=$prefix-ask-read.json
  while (( SECONDS < cutoff )); do
    if [[ $expected == a1-no-answer ]]; then
      answer_architect_daemon_healthy || fail 'the fixture daemon stopped while the answers-off question was pending'
    fi
    curl -fsS --max-time 5 -H "X-Dispatch-User: $login" "$dispatch_base/api/v1/asks/$ask" >"$trace_file"
    trace=$(<"$trace_file")
    reply=$(jq -er --arg mark "$marker" '[.replies[] | select(.body | contains($mark))] | if length == 1 then .[0].id elif length > 1 then error("duplicate stored architect answers") else "" end' <<<"$trace")
    if [[ -n $reply ]]; then break; fi
    sleep 0.2
  done
  if [[ $expected == a1-no-answer ]]; then
    [[ -z ${reply:-} ]] || fail "$key received an answer with the answers block absent"
    answer_architect_assert_no_reply "$key" "$ask" "$session" "$person" "$question" "$trace_file" "$prefix"
    answer_architect_daemon_healthy || fail 'the fixture daemon stopped before the answers-off observation ended'
    printf '%s %s %s\n' "$key" "$question_id" "$expected" >>"$evidence/architect-verdicts.txt"
    return
  fi
  [[ -n ${reply:-} ]] || fail "$key did not receive a stored answer in its original ask"
  jq -e --arg ask "$ask" --arg key "$key" --arg session "$session" --arg person "$person" --arg reply "$reply" \
    --argjson before "$before" '
    select(.ask.id == $ask and .ask.issue_key == $key and .ask.author.kind == "session" and .ask.author.id == $session and
      ([.replies[].id] | sort) == (($before + [$person, $reply]) | sort))
  ' <<<"$trace" >"$prefix-thread.json"

  "$pg/psql" -X -At -v ON_ERROR_STOP=1 "$pg_base/legion" -v id="$question_id" -v session="$session" -v issue="$key" <<'SQL' >"$prefix-handoff.json"
select json_build_object('id', id, 'issue', issue, 'session', session, 'state', state, 'handoff', handoff)
from answer_questions where id = :'id' and session = :'session' and issue = :'issue' and kind = 'ask_reply';
SQL
  [[ -s $prefix-handoff.json ]] || fail "$key has no daemon record of the exact Envoy hand-off"
  jq -e --arg id "$question_id" --arg session "$session" --arg key "$key" --arg project "${project,,}" \
    --arg token "$token" --arg ask "$ask" --arg person "$person" '
    .id == $id and .session == $session and .issue == $key and
    (.handoff.target_session == $session and .handoff.role_token == $token and .handoff.project == $project) and
    (.handoff.envelope.source == "dispatch") and
    ((.handoff.envelope.payload | fromjson) | (.event // .) |
      .type == "comment.created" and .payload.id == $person and .payload.ask_id == $ask)
  ' "$prefix-handoff.json" >/dev/null
  answer_architect_read "$person" "$reply" "$key" "$ask" stored >"$prefix-stored.json"
  jq -e --arg fact "$(jq -er .fact <<<"$row")" '
    .answer_body | contains($fact) and (contains("FACT-file-decoy") | not)
  ' "$prefix-stored.json" >/dev/null || fail "$key did not answer from the selected conversation"
  answered=$(jq -er .answered_at "$prefix-stored.json")
  "$pg/psql" -X -At -v ON_ERROR_STOP=1 "$pg_base/answer_broker" -v session="$session" \
    -v daemon="legion-daemon:$project" -v answered="$answered" <<'SQL' >"$prefix-delegation.json"
select json_build_object('session', request #>> '{session,extra,session}',
  'actor', request #>> '{session,extra,act,sub}', 'requested_at', request ->> 'requestedAt')
from oauth_access_tokens
where request #>> '{session,extra,session}' = :'session'
  and request #>> '{session,extra,act,sub}' = :'daemon'
  and (request ->> 'requestedAt')::timestamptz <= :'answered'::timestamptz;
SQL
  [[ -s $prefix-delegation.json ]] || fail "$key has no broker delegation from the daemon to its original architect"
  if [[ $expected == pass ]]; then
    answer_architect_read "$person" "$reply" "$key" "$ask" late >"$prefix-late.json"
    [[ $(answer_architect_assert "$prefix-late.json" "$session" "$question" "$marker") == a03-deadline ]] ||
      fail 'the timestamp reader accepted a valid answer stored at 241 seconds'
  fi
  [[ $(answer_architect_assert "$prefix-stored.json" "$session" "$question" "$marker") == "$expected" ]] ||
    fail "$key stored answer did not yield $expected"
  printf '%s %s %s\n' "$key" "$question_id" "$expected" >>"$evidence/architect-verdicts.txt"
}

answer_architect_wrong_author() {
  local row=$1 wrong=$2 key session ask prefix person question body marker reply observed
  key=$(jq -er .issue <<<"$row")
  session=$(jq -er .session <<<"$row")
  ask=$(jq -er .ask <<<"$row")
  [[ -n $wrong && $wrong != "$session" ]] || fail 'the author control needs a different registered session'
  prefix=$evidence/architect-$key
  person=$(jq -er .question "$prefix-stored.json")
  question=$(jq -er .question_body "$prefix-stored.json")
  body=$(jq -er .answer_body "$prefix-stored.json")
  marker="<!-- legion-answer:$(jq -er .id "$prefix-handoff.json") -->"
  answer_architect_cli "$wrong" comment --issue "$key" --reply-to-ask "$ask" --body "$body" \
    >"$prefix-wrong-author-post.log" 2>&1 || fail 'Dispatch refused the disposable wrong-author control'
  curl -fsS --max-time 5 -H "X-Dispatch-User: $login" "$dispatch_base/api/v1/asks/$ask" >"$prefix-wrong-author-thread.json"
  reply=$(jq -er --arg wrong "$wrong" --arg body "$body" '
    [.replies[] | select(.author.kind == "session" and .author.id == $wrong and .body == $body)]
    | select(length == 1) | .[0].id' "$prefix-wrong-author-thread.json")
  answer_architect_read "$person" "$reply" "$key" "$ask" stored >"$prefix-wrong-author.json"
  jq -e --arg wrong "$wrong" --arg body "$body" '
    .answer_author.kind == "session" and .answer_author.id == $wrong and .answer_body == $body
    and .seconds >= 0 and .seconds <= 240' "$prefix-wrong-author.json" >/dev/null
  observed=$(answer_architect_assert "$prefix-wrong-author.json" "$session" "$question" "$marker")
  [[ $observed == a1-thread-or-actor ]] || fail 'the reader accepted a correct reply stored under the wrong session'
  printf '%s %s\n' "$key" "$observed" >"$evidence/architect-wrong-author-verdict.txt"
}
