# Scores one client and agent pair of harness-acp-clients.sh: reads the pair's evidence.json (the
# steps the kit ran, each with the tap records it saw and its pane) and writes one row per checklist
# item. A check that has nothing to read reports UNKNOWN and names what it could not
# read; it never passes on nothing.

def recs($s): (.steps[$s].records // []);
def at: "\(.file):\(.line)";
def frames: map(select(.frame != null));
def requests($m): map(select(.dir == "c2a" and .frame.method == $m and .frame.id != null));
def answer($q; $rs): first($rs[] | select(.dir == "a2c" and .file == $q.file and .frame != null
  and (.frame | has("method") | not) and .frame.id == $q.frame.id)) // null;
def squash: gsub("[^A-Za-z0-9]"; "");
def count($needle): if $needle == "" then 0 else (split($needle) | length) - 1 end;
def ran($s): .steps[$s] != null;
def pane_ref($s): .steps[$s].pane_file // empty;

# The agent's reply text in $rs: its agent_message_chunk text, in order.
def reply($rs): [$rs[] | select(.dir == "a2c" and .frame.method == "session/update")
  | .frame.params.update | select(.sessionUpdate == "agent_message_chunk") | .content.text // empty] | join("");

# Why the agent said nothing: its first error answer, else the last line of its stderr that reads
# like an error.
def agent_error($rs; $stderr): (first($rs[] | select(.dir == "a2c" and .frame.error != null)
  | .frame.error | "\(.code): \(.message)") // null) as $answer
  | ($stderr | split("\n") | map(select(test("(?i)error|auth|401|403|denied|api key|login"))) | last) as $line
  | [$answer, $line] | map(select(. != null)) | join("; ");

# Whether $pane shows the reply to $prompt: when the reply holds the token the prompt asked for,
# the token must appear more often than the prompt's own echo holds it; otherwise the pane must hold
# the last 24 letters and digits of the reply. Both compare letters and digits alone, so a client's
# wrapping, borders and markup change nothing.
def shows_reply($pane; $prompt; $token; $reply):
  ($pane | squash) as $p
  | if ($reply | squash | contains($token | squash))
    then {how: "token", token: $token, outside_prompt: (($p | count($token | squash)) - ($p | count($prompt | squash)))}
      | .shown = (.outside_prompt > 0)
    else ($reply | squash | .[-24:]) as $tail
      | {how: "reply tail", tail: $tail, shown: (($tail | length) >= 8 and ($p | contains($tail)))}
    end;

def row($item; $result; $observed; $evidence): {item: $item, result: $result, observed: $observed, evidence: $evidence};

# The steps each item rests on, whose timed-out waits (notes.timeouts) the item's observed carries.
def rests_on: {C1: ["s1"], C2: ["s1"], C3: ["s1", "s2"], C4: ["s1", "s2"], C5: ["s3"], C6: ["s4"],
  C7: ["s5a", "s5a-next"], C8: ["s6"], C9: ["s6", "s5b"], C10: ["s5a", "s5b"],
  C11: ["s6-quit", "s6-end", "s5a-quit", "s5b-quit"], C12: ["s7"], C13: ["s6-continue"], C14: ["s6-catalog"],
  C15: ["s8-crash", "s8"], C16: ["s3"], C17: ["s8-continue", "s8-end"]};

def loaded($rs; $sid):
  [$rs[] | select(.dir == "c2a" and .frame.method == "session/load" and .frame.params.sessionId == $sid)
    | . as $q | answer($q; $rs) | select(.frame.result != null)];

# Whether the step's first prompt had its answer when the kit pressed the second key (notes.
# first_answered: true, false, or null when the step had sent no prompt yet).
def first_answered($s): .steps[$s].notes.first_answered;
def after_key_pane($s): .steps[$s].notes.after_key_pane // empty;

. as $e
| ($e.steps | keys) as $ran
| ($e.agent | IN("legion", "legion-split")) as $harness
| (recs("s1") + recs("s2")) as $run1
| ($run1 | frames | requests("initialize") | first // null) as $init
| ($run1 | frames | requests("session/new") | first // null) as $new
| (if $new then answer($new; $run1) else null end) as $newAnswer
| (recs("s2") | frames | requests("session/prompt")) as $s2prompts
| ($newAnswer.frame.result.sessionId // $s2prompts[0].frame.params.sessionId // null) as $sid
| ($e.prompts.s2 // "") as $s2prompt
| reply(recs("s2")) as $s2reply
| ("ok-" + $e.nonces.run1) as $token
| ($run1 | map(select(.dir == "c2a")) | length) as $c2aCount
| ($run1 | map(select(.bad != null)) | map(at)) as $bad
| [
  # C1: the client opens a session.
  (if $c2aCount == 0 then
     row("C1"; "UNKNOWN"; {why: "no c2a line in run 1's tap logs", bad_lines: $bad, agent_error: agent_error($run1; $e.agent_stderr)}; $bad)
   else
     ($init.frame.params.clientCapabilities // null) as $caps
     | row("C1"; (if $init != null and $new != null then "PASS" else "FAIL" end);
         {initialize: ($init != null), session_new: ($new != null), bad_lines: $bad,
          capabilities: (if $caps == null then null else
            {fs: $caps.fs, terminal: $caps.terminal, session: $caps.session, subagents: $caps.subagents,
             elicitation: ($caps.elicitation != null), meta: ($caps._meta // {} | keys)} end)};
         ([$init, $new] | map(select(. != null) | at)) + $bad)
   end),

  # C2: session/new names the kit's work directory.
  (if $new == null then row("C2"; "UNKNOWN"; {why: "no session/new in run 1"}; [])
   else ($new.frame.params.cwd // null) as $cwd
     | row("C2"; (if $cwd == $e.workdir then "PASS" else "FAIL" end); {cwd: $cwd, workdir: $e.workdir}; [$new | at])
   end),

  # C3: one session/prompt for the one submit of S2.
  (if $new == null then row("C3"; "UNKNOWN"; {why: "C1: no session/new in run 1"}; [])
   else row("C3"; (if ($s2prompts | length) == 1 then "PASS" else "FAIL" end);
     {prompts: ($s2prompts | length), text: ([$s2prompts[].frame.params.prompt[]?.text // empty])};
     ($s2prompts | map(at)) + [pane_ref("s2")])
   end),

  # C4: the pane shows the agent's reply.
  (if ($s2prompts | length) != 1 then row("C4"; "UNKNOWN"; {why: "C3 did not pass: S2 sent \($s2prompts | length) prompts"}; [pane_ref("s2")])
   elif $s2reply == "" then
     row("C4"; "UNKNOWN"; {why: "the agent sent no reply text in S2", agent_error: agent_error(recs("s2"); $e.agent_stderr),
       answer: (answer($s2prompts[0]; recs("s2")).frame // null | {result, error})}; [($s2prompts[0] | at), pane_ref("s2")])
   else shows_reply($e.steps.s2.pane; $s2prompt; $token; $s2reply) as $shown
     | row("C4"; (if $shown.shown then "PASS" else "FAIL" end); $shown + {reply: ($s2reply | .[0:200])}; [pane_ref("s2")])
   end),

  # C5: what the second submit of S3 became.
  (if ($e.holds_turn | not) then row("C5"; "NA"; {why: "\($e.agent) holds no turn"}; [])
   elif ran("s3") | not then row("C5"; "UNKNOWN"; {why: "S3 did not run"}; [])
   else recs("s3") as $rs
     | ($rs | frames | requests("session/prompt")) as $ps
     | ($rs | frames | map(select(.dir == "c2a" and .frame.method == "_session/steering"))) as $steer
     | if ($ps | length) == 0 then row("C5"; "UNKNOWN"; {why: "S3's first submit sent no session/prompt"}; [pane_ref("s3")])
       else $ps[0] as $p1 | answer($p1; $rs) as $a1
         | ([$steer[] | answer(.; $rs).frame.result // empty] | first // null) as $steerAnswer
         | if first_answered("s3") == true then
             row("C5"; "UNKNOWN"; {why: "the first prompt was answered before the second submit", answer: $a1.frame.result}; ([$p1, $a1] | map(select(. != null) | at)) + [pane_ref("s3"), after_key_pane("s3")])
           elif first_answered("s3") == null then
             row("C5"; "UNKNOWN"; {why: "the kit has no note of the first prompt at the second submit (notes.first_answered)"}; [($p1 | at), pane_ref("s3")])
           elif $steerAnswer.outcome? == "promptRequired" then
             row("C5"; "UNKNOWN"; {why: "the agent answered the steering promptRequired: no turn was running", steering_answer: $steerAnswer}; [$steer[] | at])
           else ($ps[1:] | map(select(.file == $p1.file and ($a1 == null or .t_ns < $a1.t_ns)))) as $during
             | ($ps[1:] | map(select(.file != $p1.file or ($a1 != null and .t_ns >= $a1.t_ns)))) as $after
             | (if ($steer | length) > 0 then "steer" elif ($during | length) > 0 then "concurrent"
                elif ($after | length) > 0 then "queued" else "dropped" end) as $class
             | row("C5"; (if $class == "steer" and $harness and $steerAnswer.outcome != "injected" then "FAIL"
                 elif $class == "steer" or $class == "concurrent" then "PASS" else "FAIL" end);
                 {class: $class, prompts: ($ps | length), steering: ($steer | length), steering_answer: $steerAnswer,
                  first_answer: ($a1.frame.result.stopReason // null)};
                 ([$p1] + $ps[1:] + $steer | map(at)) + [pane_ref("s3"), after_key_pane("s3")])
           end
       end
   end),

  # C6: cancel reaches the agent and ends the turn as cancelled.
  (if ($e.holds_turn | not) then row("C6"; "NA"; {why: "\($e.agent) holds no turn"}; [])
   elif ran("s4") | not then row("C6"; "UNKNOWN"; {why: "S4 did not run"}; [])
   else recs("s4") as $rs
     | ($rs | frames | requests("session/prompt")) as $ps
     | ($rs | frames | map(select(.dir == "c2a" and .frame.method == "session/cancel"))) as $cancel
     | if ($ps | length) == 0 then row("C6"; "UNKNOWN"; {why: "S4 sent no session/prompt"}; [pane_ref("s4")])
       else answer($ps[0]; $rs) as $a
         | if first_answered("s4") == true then
             row("C6"; "UNKNOWN"; {why: "the prompt was answered before the cancel key", answer: $a.frame.result}; ([$ps[0], $a] | map(select(. != null) | at)) + [pane_ref("s4"), after_key_pane("s4")])
           elif first_answered("s4") == null then
             row("C6"; "UNKNOWN"; {why: "the kit has no note of the prompt at the cancel key (notes.first_answered)"}; [($ps[0] | at), pane_ref("s4")])
           else ($a.frame.result.stopReason // null) as $stop
             | row("C6"; (if ($cancel | length) > 0 and $stop == "cancelled" then "PASS" else "FAIL" end);
                 {cancel_sent: (($cancel | length) > 0), stop_reason: $stop, error: ($a.frame.error // null)};
                 ([$ps[0]] + $cancel + [$a] | map(select(. != null) | at)) + [pane_ref("s4"), after_key_pane("s4")])
           end
       end
   end),

  # C7: after the first injection the client still sends prompts.
  (recs("s5a") | map(select(.dir == "inj"))) as $inj
  | (if ($inj | length) == 0 then
       row("C7"; "UNKNOWN"; {why: "no frame was injected in S5's first run: its prompt was never answered",
         prompts: (recs("s5a") | frames | requests("session/prompt") | length), agent_error: agent_error(recs("s5a"); $e.agent_stderr)}; [pane_ref("s5a")])
     else (recs("s5a-next") | frames | requests("session/prompt")) as $next
       | row("C7"; (if ($next | length) > 0 then "PASS" else "FAIL" end);
           {next_prompts: ($next | length), title_shown: ($e.steps["s5a-next"].pane // "" | contains("kit-injected-title"))};
           ($inj + $next | map(at)) + [pane_ref("s5a"), pane_ref("s5a-next")])
     end),

  # C8: the reopened client loads S2's session. A client whose agent answered no initialize in S6
  # (Nori drops an agent after 15 s) had no agent to load into, which measures the agent's start.
  (if ran("s6") | not then row("C8"; "UNKNOWN"; {why: "S6 did not run"}; [])
   elif $sid == null then row("C8"; "UNKNOWN"; {why: "run 1 recorded no session id"}; [])
   else recs("s6") as $rs | ($e.steps.s6.notes.path // "none") as $path
     | ($rs | frames | map(select(.dir == "c2a" and (.frame.method == "session/load" or .frame.method == "session/resume")))) as $loads
     | ($loads | map(select(.frame.params.sessionId == $sid))) as $mine
     | ($rs | frames | requests("session/list") | length) as $lists
     | ($e.steps.s6.notes.catalog_before_selection // null) as $before
     | ($e.steps.s6.notes.local_picker_excludes_catalog_probe == true) as $local
     | ($rs | frames | requests("initialize")) as $inits
     | if ($mine | length) == 0 and ($inits | length) > 0 and ([$inits[] | answer(.; $rs)] | map(select(. != null)) | length) == 0 then
         row("C8"; "UNKNOWN"; {why: "the agent answered no initialize in S6, so there was no agent to load the session into"};
           ($inits | map(at)) + [pane_ref("s6")])
       else row("C8"; (if any($mine[]; answer(.; $rs).frame.result != null) then "PASS" else "FAIL" end);
         {path: (if $path == "picker" and $local then "picker through its own store"
                 elif $path == "picker" then (if $lists > 0 then "picker with an ACP catalog request" else "picker, source not confirmed" end)
                 elif $path == "flag" then "flag" elif $path == "store" then "own store" else "none: no attach form and no picker" end),
          method: ($mine[0].frame.method // null), session: $sid,
          catalog_requests: $lists, catalog_requests_before_selection: $before,
          local_picker_excludes_catalog_probe: $local,
          other_loads: ($loads - $mine | map(.frame.params.sessionId)),
          new_sessions: ($rs | frames | requests("session/new") | length)};
         ($loads | map(at)) + [pane_ref("s6")])
       end
   end),

  # C9: the reopened session shows S2's reply.
  (recs("s6") | frames | map(select(.dir == "c2a" and (.frame.method == "session/load" or .frame.method == "session/resume")
     and .frame.params.sessionId == $sid))) as $mine
  | ($e.steps.s5b.pane // "") as $s5b
  | {compaction_summary_shown: ($s5b | contains("kit-injected-summary")), child_message_shown: ($s5b | contains("kit-injected-child-message")),
     notice_shown: ($s5b | contains("kit-injected-notice"))} as $injected
  | (if ($mine | length) == 0 then row("C9"; "UNKNOWN"; {why: "C8 did not pass", injected: $injected}; [pane_ref("s5b")])
     elif $s2reply == "" then row("C9"; "UNKNOWN"; {why: "S2 had no reply text to look for", injected: $injected}; [pane_ref("s6"), pane_ref("s5b")])
     else shows_reply($e.steps.s6.pane; $s2prompt; $token; $s2reply) as $shown
       | row("C9"; (if $shown.shown then "PASS" else "FAIL" end); $shown + {injected: $injected,
           load_answer: (answer($mine[0]; recs("s6")).frame // null | {result: (.result != null), error})};
           [($mine[0] | at), pane_ref("s6"), pane_ref("s5b")])
     end),

  # C10: the client answers a notification the agent sent with an error whose id is null. The
  # plan's row asks only that observed list those errors; PASS when there are none is the kit's own
  # rule, and only the agent's own frames count (coordinator, 2026-12-20: C10 counts only messages
  # the Legion gateway sends). Each error names what it answered where its own text says (Nori's
  # data, Toad's message). An error counts unless its log holds injected frames and it does not
  # name a method or update kind that the agent itself sent in that log; the rest are listed as
  # answers to injected frames.
  (([$e.steps[] | .records[]?]) as $rs
  | ([$rs[] | select(.dir == "a2c" and .frame.method != null and (.frame | has("id") | not))] | length) as $notes
  | if $notes == 0 then row("C10"; "UNKNOWN"; {why: "the agent sent no notification, so no reply could be judged"}; [])
    else ($rs | frames | map(select(.dir == "c2a" and (.frame | has("method") | not) and (.frame | has("id")) and .frame.id == null and .frame.error != null))
       | map({at: at, file: .file, code: .frame.error.code, about: (.frame.error
         | (.data | if type == "string" then . elif type == "object" then (.error // "" | capture("unknown variant `(?<v>[^`]+)`") | .v) else empty end)
           // (.message // "" | capture("'(?<m>[^']+)' is not an exposed method") | .m)
           // (if (.message // "" | test("SessionUpdate")) then "a session/update variant" else null end))})) as $null
    | ($null | map(. as $n
       | ([$rs[] | select(.file == $n.file and .dir == "inj")]) as $inj
       | ([$rs[] | select(.file == $n.file and .dir == "a2c" and .frame.method != null) | .frame.method, (.frame.params.update.sessionUpdate // empty)]) as $sent
       | ([$inj[] | .frame.method, (.frame.params.update.sessionUpdate // empty)]) as $injected
       | $n + {source: (if ($inj | length) == 0 then "agent"
           elif $n.about != null and ($sent | index($n.about)) != null then "agent"
           elif $n.about != null and ($injected | index($n.about)) != null then "injected"
           else "unattributed" end)})) as $judged
    | ($judged | map(select(.source == "agent"))) as $counted
    | row("C10"; (if ($counted | length) == 0 then "PASS" else "FAIL" end);
        {rule: "the kit's: PASS when no c2a error whose id is null answers a frame the agent sent",
         null_id_errors: ($counted | map(del(.file, .source))),
         injected_null_id_errors: ($judged | map(select(.source == "injected") | del(.file, .source))),
         unattributed_null_id_errors: ($judged | map(select(.source == "unattributed") | del(.file, .source)))};
        $counted | map(.at))
    end),

  # C11: on each quit the agent exits within 5 s. A quit of a client that had already exited
  # exercised nothing, a run that started no agent (acpx's S6 reads its own store) has none to
  # watch, and a quit whose keys did not end the client within 10 s is the kit's failure to quit,
  # not a measure of the agent's exit.
  ([$e.steps | to_entries[] | select(.value.notes.quit != null) | {step: .key} + .value.notes.quit]) as $quits
  | ($quits | map(select(.client_already_exited != true and .agents > 0 and .client_exited_s != null))) as $tried
  | ($quits | map(select(.client_already_exited != true and .client_exited_s == null) | .step)) as $stuck
  | (if ran("s6") | not then row("C11"; "UNKNOWN"; {why: "S6 did not run"}; [])
     elif ($tried | length) == 0 then
       row("C11"; "UNKNOWN"; {why: "no quit ended a running client that had an agent to watch", quits: $quits}
         + (if ($stuck | length) > 0 then {not_quit: "the quit keys did not end the client in \($stuck | join(", "))"} else {} end); [])
     else row("C11"; (if ($tried | all(.agent_gone_s != null and .agent_gone_s <= 5)) then "PASS" else "FAIL" end); {quits: $quits}
         + (if ($stuck | length) > 0 then {not_quit: "the quit keys did not end the client in \($stuck | join(", "))"} else {} end);
       [$e.steps | to_entries[] | select(.value.notes.quit != null) | .value.records[] | select(.dir == "exit") | at]
         + [$stuck[] | "panes/\(.).txt"])
     end),

  (if $harness | not then row("C12"; "NA"; {why: "S7 requires the Legion harness"}; [])
   elif $sid == null or (ran("s7") | not) then row("C12"; "UNKNOWN"; {why: "no large-history attachment reading"}; [])
   else loaded(recs("s7"); $sid) as $loads
     | ($loads[0].frame.result._meta["dev.theorem.legion/load"] // {}) as $read
     | ($e.steps.s7.notes.elapsed_s // null) as $elapsed
     | row("C12"; (if ($loads | length) == 1 and $read.fromCheckpoint == true and
           ($read.bytesRead | type) == "number" and $read.bytesRead > 0 and
           ($read.rowsRead | type) == "number" and $read.rowsRead > 0 and $elapsed != null and
           $e.steps.s7.notes.ready == true then "PASS" else "FAIL" end);
         {elapsed_s: $elapsed, from_checkpoint: $read.fromCheckpoint, bytes_read: $read.bytesRead, rows_read: $read.rowsRead};
         ($loads | map(at)) + ["historyfixture.log", pane_ref("s7")])
   end),

  # C13 requires a continued turn on the original session, not a successful new conversation.
  (if $harness | not then row("C13"; "NA"; {why: "requires the Legion harness"}; [])
   elif $sid == null or (ran("s6-continue") | not) then row("C13"; "UNKNOWN"; {why: "no original session or continuation attempt"}; [])
   else recs("s6-continue") as $rs
     | ($rs | requests("session/prompt")) as $prompts
     | ($prompts[0] // null) as $p
     | (if $p then answer($p; $rs) else null end) as $a
     | ([$rs[] | select(.dir == "a2c" and .frame.method == "session/update" and .frame.params.sessionId == $sid)] | reply(.)) as $text
     | row("C13"; (if ($prompts | length) == 1 and $p.frame.params.sessionId == $sid and
           $a.frame.result.stopReason == "end_turn" and ($text | contains("kit continuation confirmed")) and
           ($e.steps["s6-continue"].pane | squash | contains("kitcontinuationconfirmed"))
         then "PASS" else "FAIL" end);
         {same_session: ($p.frame.params.sessionId == $sid), stop_reason: $a.frame.result.stopReason, reply: $text};
         ([$p, $a] | map(select(. != null) | at)) + [pane_ref("s6-continue")])
   end),

  # C14 checks the actual ACP session/list result, distinct from Nori's local resume picker.
  (if $harness | not then row("C14"; "NA"; {why: "requires the Legion harness"}; [])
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
          catalog_only_probe_seen: $control, acp_tui_listed_both: $tui};
         ["session-list.jsonl", pane_ref("s6-catalog")])
   end),

  (if $harness | not then row("C15"; "NA"; {why: "requires the Legion harness"}; [])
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
   end),

  (if $harness | not then row("C16"; "NA"; {why: "requires the Legion harness"}; [])
   elif ran("s3") | not then row("C16"; "UNKNOWN"; {why: "the tool turn did not run"}; [])
   else (first(recs("s3")[] | select(.dir == "a2c" and .frame.params.update.sessionUpdate == "tool_call" and .frame.params.update.name == "bash")) // null) as $tool
     | (first(recs("s3")[] | select(.dir == "a2c" and .frame.params.update.toolCallId == $tool.frame.params.update.toolCallId
           and .frame.params.update.status == "in_progress")) // null) as $started
     | ($e.steps.s3.pane // "" | split("\n") | any(.[]; test("bash|Bash|Ran sleep 20|^\\s*[•◦] Running sleep 20\\s*$|^\\s*▸ [1-9][0-9]* tool calls?"))) as $shown
     | row("C16"; (if $tool != null and $started != null and $shown then "PASS" else "FAIL" end);
         {tool: $tool.frame.params.update.name, running: ($started != null), shown: $shown};
         ([$tool, $started] | map(select(. != null) | at)) + [pane_ref("s3")])
   end),

  (if $harness | not then row("C17"; "NA"; {why: "requires the Legion harness"}; [])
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
   end)
]
| map(. as $r | ([rests_on[$r.item][] as $s | ($e.steps[$s].notes.timeouts // [])[] | "\($s): \(.)"]) as $waits
  | if ($waits | length) > 0 then .observed += {waits_timed_out: $waits} else . end)
| map({client: $e.client, client_version: $e.client_version, agent: $e.agent} + .)
