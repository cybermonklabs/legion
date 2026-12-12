# Fail-closed sanitizer: one output record or withholding marker per source line.
# Never emit arbitrary message, error, attribute or unparseable text.
def parse_slog:
  . as $line | (try fromjson catch null) as $json
  | if ($json | type) == "object" then $json
    else
      [match("[A-Za-z_][A-Za-z0-9_.-]*=(\"(?:[^\"\\\\]|\\\\.)*\"|[^[:space:]\"=]+)"; "g")] as $tokens
      | if ($tokens | length) > 0 and ($tokens | map(.string) | join(" ")) == $line then
          try (reduce $tokens[] as $token ({};
            ($token.string | index("=")) as $at
            | ($token.string[0:$at]) as $key
            | ($token.string[$at+1:]) as $value
            | if has($key) then error("duplicate attribute") else
                # A Go escape such as \x1b in an error field is not JSON; withhold that field, not the line.
                .[$key] = (if ($value | startswith("\"")) then (try ($value | fromjson) catch null) else $value end)
              end)) catch null
        else null end
    end;
def parse_stack_line:
  if test("^stack\\.sh: waiting for Dispatch's block-index backfill in dispatch_replay_[0-9a-f]{16} \\(at most [0-9]{1,6} s\\)$") then
    (capture("dispatch_replay_(?<key>[0-9a-f]{16}) \\(at most (?<bound>[0-9]{1,6}) s\\)$")) as $m
    | {message_class:"stack.sh: waiting for block-index backfill",
       fields:{template_key:$m.key,bound_seconds:($m.bound|tonumber)}}
  elif test("^stack\\.sh: block-index backfill: [0-9]{1,12} entries owed after [0-9]{1,6} s$") then
    (capture(": (?<owed>[0-9]{1,12}) entries owed after (?<elapsed>[0-9]{1,6}) s$")) as $m
    | {message_class:"stack.sh: block-index backfill progress",
       fields:{owed:($m.owed|tonumber),elapsed_seconds:($m.elapsed|tonumber)}}
  elif test("^stack\\.sh: Dispatch exited while the block index still owed [0-9]{1,12} entries; see ") then
    (capture("still owed (?<owed>[0-9]{1,12}) entries;")) as $m
    | {message_class:"stack.sh: dispatch exited during block-index backfill",
       fields:{owed:($m.owed|tonumber)}}
  elif test("^stack\\.sh: Dispatch still owes [0-9]{1,12} block-index entries after [0-9]{1,6} s; see ") then
    (capture("still owes (?<owed>[0-9]{1,12}) block-index entries after (?<elapsed>[0-9]{1,6}) s;")) as $m
    | {message_class:"stack.sh: block-index backfill timeout",
       fields:{owed:($m.owed|tonumber),elapsed_seconds:($m.elapsed|tonumber)}}
  elif test("^stack\\.sh: block-index backfill done after [0-9]{1,6} s$") then
    (capture("after (?<elapsed>[0-9]{1,6}) s$")) as $m
    | {message_class:"stack.sh: block-index backfill done",
       fields:{elapsed_seconds:($m.elapsed|tonumber)}}
  elif test("^stack\\.sh: seed dump [0-9a-f]{64}: the block-index waits leave out its unindexable documents( [0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}){1,8}$") then
    (capture("seed dump (?<seed>[0-9a-f]{64}): ")) as $m
    | {message_class:"stack.sh: block-index waits leave out unindexable documents",
       fields:{seed_dump_sha256:$m.seed,
               artifact_ids:[match("[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"; "g").string]}}
  else null end;
def known_message:
  . == "dispatch: block index" or
  . == "dispatch: block index reconciliation" or
  . == "dispatch: block index could not read the events after its build's cursor" or
  . == "dispatch: block index could not write the nodes of the rows another build wrote" or
  . == "dispatch: block index skipped a document holding an element this build cannot read" or
  . == "dispatch: block index skipped a document it could not index" or
  . == "dispatch: block index skipped an item it could not index" or
  . == "dispatch: block index skipped the blocks of an item it could not index" or
  . == "dispatch: block index skipped text it could not index with the whole grammar" or
  . == "dispatch: block index skipped an owner it could not window" or
  . == "dispatch: block index cannot read the document; its latest version is indexed with no blocks" or
  . == "dispatch: block index read text that is not the document's latest version; the document stays owed for a later pass" or
  . == "dispatch: open database" or
  . == "dispatch: migrate database" or
  . == "dispatch: install the block schema from the store" or
  . == "dispatch: run the parent status fix" or
  . == "dispatch: give every project an owner" or
  . == "dispatch: build app context" or
  . == "dispatch: connect NATS" or
  . == "dispatch: starting embedding queue" or
  . == "dispatch: meaning search unavailable" or
  . == "dispatch: registered this server process" or
  . == "dispatch: deregistered this server process" or
  . == "dispatch: listening" or
  . == "dispatch: serve" or
  . == "dispatch: shutting down" or
  . == "dispatch: filled document_search for the documents stored before this release" or
  . == "dispatch: filled session_titles for the events stored before this release" or
  . == "dispatch: filled issue_sessions" or
  . == "dispatch: the decisions step's backfill";
def safe_int:
  if type == "string" then
    if test("^[0-9]{1,12}$") then tonumber else null end
  elif type == "number" then
    if . >= 0 and . <= 999999999999 and floor == . then . else null end
  else null end;
def safe_float:
  if type == "string" then
    if test("^[0-9]{1,12}(\\.[0-9]{1,9})?$") then tonumber else null end
  elif type == "number" then
    if . >= 0 and . <= 999999999999 then . else null end
  else null end;
def safe_bool:
  if type == "boolean" then .
  elif . == "true" then true
  elif . == "false" then false
  else null end;
def safe_timestamp:
  if type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$")
  then . else null end;
def safe_value($key):
  if $key == "time" then safe_timestamp
  elif $key == "oldest_owed_at" then if . == "none" then "none" else safe_timestamp end
  elif $key == "level" then
    if . == "DEBUG" or . == "INFO" or . == "WARN" or . == "ERROR" then . else null end
  elif $key == "artifact" or $key == "id" then
    if type == "string" and test("^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$") then . else null end
  elif $key == "kind" then
    if . == "comment" or . == "ask" or . == "message" then . else null end
  elif $key == "another_build" then safe_bool
  elif $key == "oldest_owed_age_seconds" then safe_float
  elif (["documents","items","item_blocks","texts","windows","retired","events","marked",
         "comments","object_nodes","orphans_gone","stale_lenses_gone",
         "owed_documents","owed_items","owed_item_blocks","owed_texts",
         "live_ahead","version","rows","since_start_ms"] | index($key)) != null then safe_int
  else null end;

input_line_number as $line | (parse_stack_line) as $stack
| if $stack != null then
    {source_line:$line,record_withheld:false,message_class:$stack.message_class,
     fields:$stack.fields,fields_withheld:0}
  else
    parse_slog as $record
    | if ($record | type) != "object" then
        {source_line:$line,record_withheld:true,reason:"unparseable",fields_withheld:0}
      elif ($record.msg | known_message | not) then
        {source_line:$line,record_withheld:true,reason:"unknown-message-class",fields_withheld:($record | length)}
      else
        reduce ($record | to_entries[]) as $field
          ({source_line:$line,record_withheld:false,message_class:$record.msg,fields:{},fields_withheld:0};
           if $field.key == "msg" then . else
             ($field.value | safe_value($field.key)) as $value
             | if $value == null then .fields_withheld += 1 else .fields[$field.key] = $value end
           end)
      end
  end
