# The rows of roles-v-notice-meaning (lib/role-proof/notice-meaning.sh). Its inputs, each a
# one-element array as --slurpfile gives it, are the capture's manifest ($manifest) and reader input
# ($input), the semantic report ($report), and what the shell read of the files they name ($read:
# the head, the head's facts table with its SHA-256 and its cases, each named file's SHA-256
# now, each captured envelope, the transcript's path and SHA-256). It judges no English: every
# finding compares ids, hashes, the reader's own verdicts, and whether a quote is part of its
# case's captured summary or body. It prints notice-meaning.json.

def q: tojson;
def filled: type == "string" and test("\\S");
def row($name; $findings):
  {row: $name, verdict: (if ($findings | length) == 0 then "pass" else "fail" end), findings: $findings};
def read_state:
  if type == "object" and has("read_state") then {present: true, value: .read_state} else {present: false} end;
# What a blind reader is told of a case's facts, from the probe's facts of it.
def reader_facts:
  {reason: .reason, read_state: read_state} + (if (.facts // "") != "" then {recovery: .facts} else {} end);
# What a blind reader is told of a case, from the head's facts table's row of it, whose recovery
# the probe takes as its facts field.
def table_facts: . + {facts: .recovery} | reader_facts;
# The meanings a case's facts call for: loss for a lost message, uncertainty for a present read
# state, native for an absent one.
def required:
  (if .reason == "lost" then ["loss"] else [] end) + (if .read_state.present then ["uncertainty"] else ["native"] end);
# The verdict the manifest's private map calls for: every meaning of the head's own build passes,
# each control fails the meaning its patch breaks, and no other verdict of a control is judged.
def expected($build; $meaning):
  if $build == "correct" then "pass"
  elif $build == "lost-as-expiry" and $meaning == "loss" then "fail"
  elif $build == "read-state-ignored" and $meaning == "uncertainty" then "fail"
  else null end;
def unsafe: type != "string" or test("^/") or test("(^|/)\\.\\.(/|$)");
def by_id: reduce (.[] | objects | select((.id | type) == "string")) as $c ({}; .[$c.id] = $c);
def dupes: group_by(.) | map(select(length > 1) | .[0]);
def string_list: type == "array" and all(.[]; type == "string");
def envelope($mby; $rd; $id):
  ([($mby[$id].files // [])[] | objects | select(.role == "envelope") | .path][0]) as $p
  | if ($p | type) == "string" then ($rd.envelopes[$p] // null) else null end;
# The findings of one list of hashes the report copies from hashes.json against the manifest's.
def hash_list($what; $got; $want):
  if ($got | string_list | not) then ["the report's builds.\($what) is no list of SHA-256 strings"]
  else
    [($got | dupes[] | "the report's builds.\($what) names \(.) more than once"),
     (($want - $got)[] | "the report's builds.\($what) lacks \(.), which the capture built"),
     (($got - $want)[] | "the report's builds.\($what) names \(.), which the capture did not build")]
  end;

$manifest[0] as $m
| $input[0] as $in
| $report[0] as $r
| $read[0] as $rd
| ["correct", "lost-as-expiry", "read-state-ignored"] as $builds
| ["envoy-listener", "fixturebuckets", "natsd", "relay-receiver", "role-notice-probe",
   "role-notice-probe-lost-as-expiry", "role-notice-probe-read-state-ignored"] as $binaries
| [$m.cases[] | objects] as $mcases
| [$in.cases[] | objects] as $icases
| [$r.cases[]] as $rcases
| ($mcases | by_id) as $mby
| ($icases | by_id) as $iby
| ($rcases | by_id) as $rby
| [$rd.facts_table.cases[].name] as $table_names

# ---- capture: the capture is whole, of every case of the head's facts table with that table's
# facts, unchanged since it was written, and its reader input blind --------------------------------
| [
    (if $m.kind != "notice-meaning" then "the manifest's kind is \($m.kind | q), not \"notice-meaning\"" else empty end),
    (if $m.complete != true then "the manifest says the capture is incomplete: \(($m.failures // []) | q)" else empty end),
    (if $m.head != $rd.head then "the capture was built from \($m.head | q), not from the head \($rd.head)" else empty end),
    (if ($m.reader_input | type) != "object" or $m.reader_input.sha256 != $rd.reader_input_sha256 then
       "reader-input.json's SHA-256 is \($rd.reader_input_sha256), and the manifest names \((if ($m.reader_input | type) == "object" then $m.reader_input.sha256 else null end) | q)"
     else empty end),
    (if ($m.builds | type) != "array" or ($m.builds | sort) != ($builds | sort) then
       "the manifest's builds are \($m.builds | q), not \($builds | q)" else empty end),
    (if ($m.patches | type) != "object" or ($m.patches | keys) != ($builds[1:] | sort) then
       "the manifest's patches are \($m.patches | q), not one for each of \($builds[1:] | q)" else empty end),
    (($m.binaries // {}) as $b
     | if ($b | type) != "object" then "the manifest names no binaries"
       else
         (($binaries - ($b | keys))[] | "the manifest names no SHA-256 of the binary \(.)"),
         (if ([$b["role-notice-probe", "role-notice-probe-lost-as-expiry", "role-notice-probe-read-state-ignored"]]
              | unique | length) != 3 then
            "the probes of the head and of its two controls are not three different binaries: \([$b["role-notice-probe", "role-notice-probe-lost-as-expiry", "role-notice-probe-read-state-ignored"]] | q)"
          else empty end)
       end),
    (([$mcases[] | (.files // [])[] | objects] + [($m.patches // {}) | objects | .[] | objects])[]
     | if (.path | unsafe) then "the manifest names the file \(.path | q), whose path leaves the capture"
       elif ($rd.files[.path] // null) == null then "\(.path) is missing from the capture"
       elif $rd.files[.path] != .sha256 then
         "\(.path)'s SHA-256 is \($rd.files[.path]), and the manifest names \(.sha256 | q): the file changed after the capture"
       else empty end),
    ([$mcases[] | .id] | dupes[] | "the manifest names the case id \(q) more than once"),
    ([$mcases[] | .notice_id] | dupes[] | "the manifest names the notice id \(q) for more than one case"),
    (if $m.facts_table_sha256 != $rd.facts_table.sha256 then
       "the capture's facts table is \($m.facts_table_sha256 | q), not the head's \($rd.facts_table.path), whose SHA-256 is \($rd.facts_table.sha256)"
     else empty end),
    ($builds[] as $b
     | [$mcases[] | select(.build == $b) | .case] as $held
     | (($table_names - $held)[] | "the \($b) build lacks the case \(q) of the head's facts table"),
       (($held - $table_names) | unique[] | "the \($b) build holds the case \(q), which the head's facts table has none of"),
       ($held | dupes[] | "the \($b) build holds the case \(q) more than once")),
    ($mcases[]
     | . as $c
     | "\($c.id) (\($c.build) \($c.case))" as $at
     | if ($c.id | type) != "string" or ($c.facts | type) != "object" or ($c.notice_id | type) != "string"
          or $c.facts.notice_id != $c.notice_id or $c.facts.name != $c.case or ([$c.build] | inside($builds) | not) then
         "\($at): the manifest's case is no {id, build, case, notice_id, facts} whose facts name that case and that notice id"
       else
         envelope($mby; $rd; $c.id) as $e
         | ($c.facts | reader_facts) as $f
         | ([$rd.facts_table.cases[] | select(.name == $c.case) | table_facts][0]) as $want
         | (if $want == null then empty
            else ["reason", "read_state", "recovery"][] | select($f[.] != $want[.])
              | "\($at): the manifest's facts give the \(.) \($f[.] | q), not the head's facts table's \($want[.] | q)"
            end),
           if ($e | type) != "object" then "\($at): its captured envelope is missing or no JSON object"
           else
             (if $e.event_id != $c.notice_id then "\($at): the delivered event_id is \($e.event_id | q), not the complete notice id \($c.notice_id)" else empty end),
             (if $e.dedupe_key != $c.notice_id then "\($at): the delivered dedupe_key is \($e.dedupe_key | q), not the complete notice id \($c.notice_id)" else empty end),
             (if ($e | read_state) != $f.read_state then "\($at): the delivered read_state is \($e | read_state | q), not the case's \($f.read_state | q)" else empty end)
           end,
           ($iby[$c.id] // null) as $i
           | if $i == null then "\($at): the reader input holds no case \($c.id)"
             else
               (($i | keys) - ["id", "facts", "judge", "summary", "body"] | .[]
                | "\($at): the reader input's case carries the key \(q), which a blind input holds none of"),
               (if $i.facts != $f then "\($at): the reader input gives the facts \($i.facts | q), not \($f | q)" else empty end),
               (if $i.judge != ($f | required) then "\($at): the reader input asks for \($i.judge | q), not \($f | required | q)" else empty end),
               (if ($e | type) == "object" and ($i.summary != $e.payload_summary or $i.body != $e.payload) then
                  "\($at): the reader input's summary or body is not the delivered envelope's payload_summary or payload"
                else empty end)
             end
       end),
    ([$icases[] | .id] | dupes[] | "the reader input lists the case \(q) more than once"),
    (([$icases[] | .id] - [$mcases[] | .id])[] | "the reader input's case \(q) is no case of the manifest"),
    (($in | keys) - ["about", "meanings", "report", "cases"] | .[] | "reader-input.json carries the key \(q), which a blind input holds none of")
  ] as $capture_findings

# ---- binding: the report is about this head, this capture and these builds ------------------------
| ($r.builds | if type == "object" then . else {} end) as $rb
| [
    (if $r.head != $rd.head then "the report binds to the head \($r.head | q), not \($rd.head)" else empty end),
    (if $r.reader_input_sha256 != $rd.reader_input_sha256 then
       "the report binds to the reader input \($r.reader_input_sha256 | q), and the capture's reader-input.json is \($rd.reader_input_sha256)" else empty end),
    (if $r.manifest_sha256 != $rd.manifest_sha256 then
       "the report binds to the manifest \($r.manifest_sha256 | q), and the capture's manifest.json is \($rd.manifest_sha256)" else empty end),
    (if ($r.builds | type) != "object" then "the report has no builds object {binaries, patches}" else empty end),
    (hash_list("binaries"; $rb.binaries; ([($m.binaries // {}) | objects | .[]] | unique))[]),
    (hash_list("patches"; $rb.patches; ([($m.patches // {}) | objects | .[] | objects | .sha256] | unique))[])
  ] as $binding_findings

# ---- provenance: who read, and the transcript of the reading as the report names it -------------
| ($r.reader | if type == "object" then . else {} end) as $who
| [
    (if ($r.reader | type) != "object" then "the report has no reader object {agent, model, transcript, transcript_sha256}" else empty end),
    (if ($who.agent | filled | not) then "the report's reader names no agent" else empty end),
    (if ($who.model | filled | not) then "the report's reader names no model" else empty end),
    (if ($who.transcript | filled | not) then "the report's reader names no transcript path" else empty end),
    (if ($who.transcript_sha256 | filled | not) then "the report's reader names no transcript_sha256" else empty end),
    (if ($who.transcript | filled) and $rd.transcript.sha256 == null then
       "the reader's transcript \($rd.transcript.path) is not a readable file" else empty end),
    (if $rd.transcript.sha256 != null and $who.transcript_sha256 != $rd.transcript.sha256 then
       "the transcript's SHA-256 is \($rd.transcript.sha256), and the report names \($who.transcript_sha256 | q)" else empty end)
  ] as $provenance_findings

# ---- completeness: one row for each case, with every verdict its facts call for ------------------
| [
    (($r | keys) - ["head", "reader_input_sha256", "manifest_sha256", "builds", "reader", "cases"] | .[]
     | "the report holds the key \(q), which its format has none of"),
    ($r.builds | objects | keys - ["binaries", "patches"] | .[] | "the report's builds hold the key \(q), which its format has none of"),
    ($r.reader | objects | keys - ["agent", "model", "transcript", "transcript_sha256"] | .[]
     | "the report's reader holds the key \(q), which its format has none of"),
    (range(0; $rcases | length) as $n
     | $rcases[$n]
     | if type != "object" or (.id | type) != "string" then "the report's case row \($n + 1) is no object with an id"
       elif (.verdicts | type) != "object" then "\(.id): the report's row has no verdicts object"
       else ((keys - ["id", "verdicts"])[] as $k | "\(.id): the report's row holds the key \($k | q), which its format has none of")
       end),
    ([$rcases[] | objects | .id | strings] | dupes[] | "the report has more than one row for \(.)"),
    (([$rcases[] | objects | .id | strings] - [$icases[] | .id]) | unique[] | "the report's row \(.) names no case of the reader input"),
    (([$icases[] | .id] - [$rcases[] | objects | .id | strings])[] | "the report has no row for the reader input's case \(.)"),
    ($rby | to_entries[]
     | select($iby[.key] != null and $mby[.key] != null and (.value.verdicts | type) == "object")
     | .key as $id
     | .value.verdicts as $v
     | ($mby[$id].facts | reader_facts | required) as $need
     | (($need - ($v | keys))[] | "\($id): the row has no \(.) verdict, which the case calls for"),
       ((($v | keys) - $need)[] | "\($id): the row has a \(.) verdict, which the case does not call for (it calls for \($need | join(", ")))"),
       ($v | to_entries[] | select(.key as $k | $need | index([$k]) != null) | .key as $meaning | .value
        | if type != "object" then "\($id) \($meaning): the verdict is no object {verdict, quotes}"
          else
            ((keys - ["verdict", "quotes", "note"])[] | "\($id) \($meaning): the verdict holds the key \(q), which its format has none of"),
            (if .verdict != "pass" and .verdict != "fail" then "\($id) \($meaning): the verdict is \(.verdict | q), not \"pass\" or \"fail\"" else empty end),
            (if (.quotes | type) != "array" or (.quotes | length) == 0 then
               "\($id) \($meaning): the verdict has no quotes list holding at least one quote"
             else (.quotes | to_entries[] | select(.value | filled | not) | "\($id) \($meaning): quote \(.key + 1) is no text")
             end)
          end))
  ] as $completeness_findings

# ---- quotes: each quote is part of its own case's captured summary or body ------------------------
| [
    $rby | to_entries[]
    | select($mby[.key] != null)
    | .key as $id
    | envelope($mby; $rd; $id) as $e
    | .value.verdicts | objects | to_entries[]
    | .key as $meaning
    | .value | objects | .quotes | arrays | .[] | select(filled)
    | . as $quote
    | if ($e | type) != "object" then "\($id) \($meaning): the case has no captured text to hold the quote \($quote | q)"
      elif ((($e.payload_summary // "") | strings | index($quote)) // null) != null
        or ((($e.payload // "") | strings | index($quote)) // null) != null then empty
      else "\($id) \($meaning): the quote \($quote | q) is in neither the summary nor the body the listener delivered"
      end
  ] as $quote_findings

# ---- the verdicts, through the manifest's private map ---------------------------------------------
| [
    $icases | sort_by(.id)[]
    | .id as $id
    | ($mby[$id] // null) as $c
    | select($c != null and ($c.facts | type) == "object")
    | ($c.facts | reader_facts) as $f
    | (($rby[$id] // {}).verdicts | if type == "object" then . else {} end) as $v
    | {id: $id, build: $c.build, case: $c.case, notice_id: $c.notice_id, facts: $f,
       meanings: [($f | required)[] as $meaning
         | ($v[$meaning] | if type == "object" then . else {} end) as $said
         | expected($c.build; $meaning) as $want
         | {meaning: $meaning, verdict: $said.verdict, expected: $want,
            met: (if $want == null then null else $said.verdict == $want end), quotes: $said.quotes}]}
  ] as $results
| [
    $results[] | select(.build == "correct") | . as $c | .meanings[] | select(.met != true)
    | "\($c.id) (\($c.case)) \(.meaning): the reader's verdict is \(.verdict | q), and every case of the head's own build must pass every meaning it calls for"
  ] as $correct_findings
| ([$results[] | select(.build == "lost-as-expiry") | . as $c | .meanings[] | select(.meaning == "loss") | {id: $c.id, case: $c.case} + .]
   | if length == 0 then ["the lost-as-expiry build has no loss row, so its control judged nothing"]
     else [.[] | select(.met != true)
       | "\(.id) (\(.case)) loss: the reader's verdict is \(.verdict | q); the lost-as-expiry control must fail every loss row, or the reading does not tell a lost message's wording from an expiry's"]
     end) as $lost_findings
| ([$results[] | select(.build == "read-state-ignored") | . as $c | .meanings[] | select(.meaning == "uncertainty") | {id: $c.id, case: $c.case} + .]
   | if length == 0 then ["the read-state-ignored build has no uncertainty row, so its control judged nothing"]
     else [.[] | select(.met != true)
       | "\(.id) (\(.case)) uncertainty: the reader's verdict is \(.verdict | q); the read-state-ignored control must fail every uncertainty row, or the reading does not tell uncertain wording from the wording of a drop with no read state"]
     end) as $ignored_findings

| [row("capture"; $capture_findings), row("binding"; $binding_findings), row("provenance"; $provenance_findings),
   row("completeness"; $completeness_findings), row("quotes"; $quote_findings), row("correct-build"; $correct_findings),
   row("lost-as-expiry"; $lost_findings), row("read-state-ignored"; $ignored_findings)] as $rows
| {check: "roles-v-notice-meaning", head: $rd.head,
   capture: {dir: $rd.capture, manifest_sha256: $rd.manifest_sha256, reader_input_sha256: $rd.reader_input_sha256},
   semantic_report: {path: $rd.report, sha256: $rd.report_sha256},
   reader: (if ($r.reader | type) == "object" then $r.reader else null end),
   transcript: $rd.transcript,
   rows: $rows, cases: $results,
   verdict: (if all($rows[]; .verdict == "pass") then "pass" else "fail" end)}
