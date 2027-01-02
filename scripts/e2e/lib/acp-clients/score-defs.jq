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

def reply($rs): [$rs[] | select(.dir == "a2c" and .frame.method == "session/update")
  | .frame.params.update | select(.sessionUpdate == "agent_message_chunk") | .content.text // empty] | join("");

def agent_error($rs; $stderr): (first($rs[] | select(.dir == "a2c" and .frame.error != null)
  | .frame.error | "\(.code): \(.message)") // null) as $answer
  | ($stderr | split("\n") | map(select(test("(?i)error|auth|401|403|denied|api key|login"))) | last) as $line
  | [$answer, $line] | map(select(. != null)) | join("; ");

def shows_reply($pane; $prompt; $token; $reply):
  ($pane | squash) as $p
  | if ($reply | squash | contains($token | squash))
    then {how: "token", token: $token, outside_prompt: (($p | count($token | squash)) - ($p | count($prompt | squash)))}
      | .shown = (.outside_prompt > 0)
    else ($reply | squash | .[-24:]) as $tail
      | {how: "reply tail", tail: $tail, shown: (($tail | length) >= 8 and ($p | contains($tail)))}
    end;

def row($item; $result; $observed; $evidence): {item: $item, result: $result, observed: $observed, evidence: $evidence};

def rests_on: {C1: ["s1"], C2: ["s1"], C3: ["s1", "s2"], C4: ["s1", "s2"], C5: ["s3"], C6: ["s4"],
  C7: ["s5a", "s5a-next"], C8: ["s6"], C9: ["s6", "s5b"], C10: ["s5a", "s5b"],
  C11: ["s6-quit", "s6-end", "s5a-quit", "s5b-quit"], C12: ["s7"], C13: ["s6-continue"], C14: ["s6-catalog"],
  C15: ["s8-crash", "s8"], C16: ["s3"], C17: ["s8-continue", "s8-end"], C18: ["s2"], C19: ["s9"]};

def loaded($rs; $sid):
  [$rs[] | select(.dir == "c2a" and .frame.method == "session/load" and .frame.params.sessionId == $sid)
    | . as $q | answer($q; $rs) | select(.frame.result != null)];

def first_answered($s): .steps[$s].notes.first_answered;
def after_key_pane($s): .steps[$s].notes.after_key_pane // empty;
