def c12($harness):
  . as $e
  | ($e.history_session // "") as $hsid
  | if $harness | not then row("C12"; "NA"; {why: "S7 requires the Legion harness"}; [])
    elif $hsid == "" or (ran("s7") | not) then row("C12"; "UNKNOWN"; {why: "no large-history attachment reading"}; [])
    else loaded(recs("s7"); $hsid) as $loads
      | ($loads[0].frame.result._meta["dev.theorem.legion/load"] // {}) as $read
      | ($e.steps.s7.notes.elapsed_s // null) as $elapsed
      | row("C12"; (if ($loads | length) == 1 and $read.fromCheckpoint == true and ($read.headSeq | type) == "number"
            and $elapsed != null and $e.steps.s7.notes.ready == true then "PASS" else "FAIL" end);
          {elapsed_s: $elapsed, session: $hsid, from_checkpoint: $read.fromCheckpoint, head_seq: $read.headSeq,
           replay_stopped_at: ($read.replayStoppedAt // null)};
          ($loads | map(at)) + ["historyfixture.log", pane_ref("s7")])
    end;

def c13($harness; $sid):
  . as $e
  | ($e.prompts.s6_continue // "") as $prompt
  | ($e.tokens.again // "") as $token
  | if $harness | not then row("C13"; "NA"; {why: "requires the Legion harness"}; [])
    elif $sid == null or (ran("s6-continue") | not) then row("C13"; "UNKNOWN"; {why: "no original session or continuation attempt"}; [])
    else recs("s6-continue") as $rs
      | recs("s6") as $s6
      | [$s6[] | select(.dir == "c2a" and (.frame.method | IN("session/load", "session/resume")) and .frame.params.sessionId == $sid)] as $reopens
      | any($reopens[]; answer(.; $s6).frame.result != null) as $reopened
      | ($rs | requests("session/prompt")) as $prompts
      | ($prompts[0] // null) as $p
      | (if $p then answer($p; $rs) else null end) as $a
      | ([$rs[] | select(.dir == "a2c" and .frame.method == "session/update" and .frame.params.sessionId == $sid)] | reply(.)) as $text
      | shows_reply($e.steps["s6-continue"].pane // ""; $prompt; $token; $text) as $shown
      | row("C13"; (if $reopened and ($prompts | length) == 1 and $p.frame.params.sessionId == $sid and
            $a.frame.result.stopReason == "end_turn" and $token != "" and ($text | contains($token)) and $shown.shown
          then "PASS" else "FAIL" end);
          {reopened: $reopened, same_session: ($p.frame.params.sessionId == $sid), stop_reason: $a.frame.result.stopReason,
           token: $token, reply: $text, shown: $shown};
          ([$p, $a] | map(select(. != null) | at)) + [pane_ref("s6-continue")])
    end;

def c14($harness; $sid):
  . as $e
  | if $harness | not then row("C14"; "NA"; {why: "requires the Legion harness"}; [])
    elif $sid == null or (($e.catalog // []) | length) == 0 then row("C14"; "UNKNOWN"; {why: "no session id or list reply to inspect"}; [])
    else ([$e.catalog[] | .result.sessions[]?]) as $listed
      | ([$listed[] | select(.sessionId == $sid and .cwd == $e.workdir)]) as $matching
      | ($e.client | IN("nori", "acp-tui")) as $stock
      | ($e.catalog_probe // "") as $probe
      | ($probe != "" and $probe != $sid and any($listed[]; .sessionId == $probe and .cwd == $e.workdir)) as $control
      | ([recs("s6-catalog")[] | select(.dir == "a2c") | .frame.result.sessions[]?]) as $native
      | (any($native[]; .sessionId == $sid) and any($native[]; .sessionId == $probe)
          and ($e.steps["s6-catalog"].pane // "" | contains("Catalog-only terminal probe"))) as $tui
      | row("C14"; (if ($matching | length) == 1 and $matching[0]._meta["dev.theorem.legion/state"] == "open" and
            ($stock | not or $control) and ($e.client != "acp-tui" or $tui) then "PASS" else "FAIL" end);
          {listed: ($listed | length), exact_match: ($matching | length), state: $matching[0]._meta["dev.theorem.legion/state"],
           catalog_only_probe_seen: $control, acp_tui_listed_both: $tui,
           list_error: (first($e.catalog[] | .error? // empty) // null)};
          ["session-list.jsonl", pane_ref("s6-catalog")])
    end;

def c15($harness; $sid):
  . as $e
  | if $harness | not then row("C15"; "NA"; {why: "requires the Legion harness"}; [])
    elif $e.steps["s8-crash"].notes.killed != true or (ran("s8") | not) then
      row("C15"; "UNKNOWN"; {why: "no killed client with an observed running tool and a reopen attempt"}; [])
    else $e.steps["s8-crash"].notes.call as $call
      | (first(recs("s8")[] | select(.dir == "a2c" and .frame.params.sessionId == $sid
           and .frame.params.update.toolCallId == $call and (.frame.params.update.status | IN("completed", "failed")))) // null) as $end
      | ($end.frame.params.update.rawOutput.status // null) as $status
      | ($end.frame.params.update.status // null) as $phase
      | row("C15"; (if ($status == "ok" and $phase == "completed") or
           ($e.agent == "legion" and $status == "may_have_run" and $phase == "failed")
           then "PASS" else "FAIL" end);
           {tool_status: $status, acp_status: $phase};
           ([$end] | map(select(. != null) | at)) + [pane_ref("s8-crash"), pane_ref("s8")])
    end;

def c16($harness):
  . as $e
  | if $harness | not then row("C16"; "NA"; {why: "requires the Legion harness"}; [])
    elif ran("s3") | not then row("C16"; "UNKNOWN"; {why: "the tool turn did not run"}; [])
    else (first(recs("s3")[] | select(.dir == "a2c" and .frame.params.update.sessionUpdate == "tool_call" and .frame.params.update.name == "bash")) // null) as $tool
      | (first(recs("s3")[] | select(.dir == "a2c" and .frame.params.update.toolCallId == $tool.frame.params.update.toolCallId
            and .frame.params.update.status == "in_progress")) // null) as $started
      | ($e.steps.s3.pane // "" | split("\n") | any(.[]; test("bash|Bash|Ran sleep 20|^\\s*[•◦] Running sleep 20\\s*$|^\\s*▸ [1-9][0-9]* tool calls?"))) as $shown
      | row("C16"; (if $tool != null and $started != null and $shown then "PASS" else "FAIL" end);
          {tool: $tool.frame.params.update.name, running: ($started != null), shown: $shown};
          ([$tool, $started] | map(select(. != null) | at)) + [pane_ref("s3")])
    end;

def c17($harness; $sid):
  . as $e
  | if $harness | not then row("C17"; "NA"; {why: "requires the Legion harness"}; [])
    elif $sid == null or (ran("s8-continue") | not) then row("C17"; "UNKNOWN"; {why: "no post-crash follow-up attempt"}; [])
    else recs("s8-continue") as $rs
      | ($rs | requests("session/prompt")) as $p
      | (if ($p | length) > 0 then answer($p[0]; $rs).frame.result.stopReason else null end) as $reason
      | ($e.steps["s8-end"].notes.quit.client_exited_s // null) as $quit
      | ($e.steps["s8-continue"].notes.prior_turn_settled == true) as $settled
      | ($e.steps["s8-continue"].notes.terminal_outcome // {}) as $terminal
      | (reply([$rs[] | select(.frame.params.sessionId == $sid)]) | contains("kit continuation confirmed")) as $reply
      | row("C17"; (if $settled and ($p | length) == 1 and $p[0].frame.params.sessionId == $sid and
           $reason == "end_turn" and $reply and $quit != null and $terminal.turn > 0 and
           $terminal.tool_result_seq > 0 and $terminal.turn_end_seq > $terminal.tool_result_seq then "PASS" else "FAIL" end);
           {prior_turn_settled: $settled, terminal_outcome: $terminal, prompts: ($p | length), stop_reason: $reason,
            continuation_reply: $reply, normal_exit_s: $quit};
           ["recovered-state.jsonl", "recovered-history.jsonl", "recovery-states.jsonl", pane_ref("s8-continue"), pane_ref("s8-end")])
    end;

def c18($harness; $sid):
  . as $e
  | ($e.definition // null) as $def
  | ($e.definition_state // []) as $answers
  | (first($answers[] | .result? | select(type == "object" and .sessionId == $sid)) // null) as $state
  | if $harness | not then row("C18"; "NA"; {why: "requires the Legion harness"}; [])
    elif $sid == null or $def == null then row("C18"; "UNKNOWN"; {why: "no session id or no definition to compare"}; [])
    elif ($answers | length) == 0 then row("C18"; "UNKNOWN"; {why: "no answer to _dev.theorem.legion/state"}; ["definition-state.stderr"])
    else row("C18"; (if $state != null and $state.agent == $def.agent and $state.agentDefinition.origin == $def.path
          and $state.agentDefinition.digest == $def.digest then "PASS" else "FAIL" end);
        {agent: ($state.agent // null), want_agent: $def.agent, origin: ($state.agentDefinition.origin // null), want_origin: $def.path,
         digest_matches: ($state != null and $state.agentDefinition.digest == $def.digest),
         error: (first($answers[] | .error? // empty) // null)};
        ["definition-state.jsonl"])
    end;

def c19($harness):
  . as $e
  | recs("s9") as $rs
  | [$rs[] | select(.dir == "a2c" and .frame.method == "session/update") | .frame.params.update
      | select(.sessionUpdate == "tool_call" or .sessionUpdate == "tool_call_update")] as $u
  | ($e.steps.s9.pane // "" | split("\n")) as $lines
  | [$lines[] | select(test("draftmark"))] as $shown
  | "\($e.client) \($e.client_version)" as $who
  | if $harness | not then row("C19"; "NA"; {why: "requires the Legion harness"}; [])
    elif ran("s9") | not then row("C19"; "UNKNOWN"; {why: "S9 did not run", client: $who}; [])
    elif any($u[]; .sessionUpdate == "tool_call" and .status == "pending" and .rawInput != null) | not then
      row("C19"; "UNKNOWN"; {why: "the gateway sent no draft tool_call (pending, with rawInput): needs #23238 on main", client: $who}; [pane_ref("s9")])
    else [($u | map(.toolCallId) | unique)[] as $id | [$u[] | select(.toolCallId == $id)] as $us
        | {id: $id, entries: ([$us[] | select(.sessionUpdate == "tool_call")] | length),
           updates: ([$us[] | select(.sessionUpdate == "tool_call_update")] | length),
           first_status: ($us[0].status // null), last_status: ([$us[] | .status // empty] | last // null),
           marker: (last($us[] | .rawInput // empty | tostring | capture("(?<m>draftmark[a-z]+)").m) // null)}] as $calls
      | [$calls[] | select(.marker == "draftmarkcommit")] as $commit
      | [$calls[] | select(.marker == "draftmarkcut")] as $cut
      | [$lines | to_entries[] | select(.value | test("draftmarkcut")) | .key] as $cutAt
      | any($cutAt[]; . as $k | $lines[$k:$k + 3] | any(.[]; test("(?i)fail|error|✗|✘|×"))) as $failedShown
      | [$rs[] | select(.dir == "c2a" and .frame.error != null) | .frame.error] as $clientErrors
      | any($lines[]; test("(?i)panic|traceback|uncaught|unhandled")) as $crashShown
      | (($commit | length) == 1 and ($cut | length) == 1 and all($calls[]; .entries == 1 and .first_status == "pending")
          and $commit[0].updates >= 2 and $commit[0].last_status == "completed" and $cut[0].last_status == "failed"
          and ($e.steps.s9.pane | count("draftmarkcommit")) == 1 and ($e.steps.s9.pane | count("draftmarkcut")) == 1
          and $failedShown and ($clientErrors | length) == 0 and ($crashShown | not)) as $pass
      | row("C19"; (if $pass then "PASS" else "FAIL" end);
          {client: $who, calls: $calls, shown: $shown[:12], failed_shown: $failedShown, client_errors: $clientErrors, crash_shown: $crashShown};
          [pane_ref("s9")])
    end;

def legion_rows($harness; $sid):
  c12($harness), c13($harness; $sid), c14($harness; $sid), c15($harness; $sid), c16($harness), c17($harness; $sid), c18($harness; $sid),
  c19($harness);
