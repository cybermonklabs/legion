# packages/envoy/scripts/lib/selection-ttl-cutoff-judge.jq
#
# The judgement of selection-ttl-cutoff.sh, run on what the read read: {mode, ttl_commit,
# switched_at (seconds, null for pre-switch), switched_text, started_at, namespace, statefulset,
# set: {error, pods}, auth (the auth.conf's text), kinds (lib/selection-ttl-cutoff-writer-kinds.json),
# reads: [[reading...], [reading...]], builds: {<commit>: {verdict, detail}}}, each reading one pod's
# {pod, connz: [page...], routez, leafz} or {pod, error}. With $stage "builds" it prints each commit a
# writer connection names, one per line, for the script to ask GitHub about; with $stage "judge" it
# answers {verdict: pass|fail|unknown, lines}. It reads an auth.conf with publishers' auth_conf and
# writes every line through forms' printable.
include "legacy-subjects-gate-forms";
include "legacy-subjects-gate-publishers";

def bucket: "envoy_session_consumers";

# tokens_overlap($a; $b) says whether some subject matches both of two subjects split into their
# tokens, by NATS's wildcard rules: internal/bus's TokensOverlap, which the auth service's rule
# (natscallout's writesSessionConsumers) weighs a grant's publish entries with.
def tokens_overlap($a; $b):
  def step($i):
    if $i >= ($a | length) or $i >= ($b | length) then ($a | length) == ($b | length)
    elif $a[$i] == ">" or $b[$i] == ">" then true
    elif $a[$i] != "*" and $b[$i] != "*" and $a[$i] != $b[$i] then false
    else step($i + 1) end;
  step(0);

# writes_keys says whether a static user with these permissions (an auth.conf user's, as auth_conf
# reads it) may publish a key subject of the bucket, $KV.envoy_session_consumers.<key>: its publish
# allow list is missing, empty or holds a blank entry, which nats-server reads as every subject
# (natsgrant.OpenDirection), or one of its entries overlaps the bucket's keys. Its deny list is not
# read, as the auth service's rule reads none, so a user it allows and denies is a writer here too.
def writes_keys:
  ["$KV", bucket, ">"] as $keys
  | (.publish.allow // []) as $allow
  | ($allow | length) == 0
    or any($allow[]; gsub("\\s"; "") == "")
    or any($allow[]; gsub("^\\s+|\\s+$"; "") | split(".") | tokens_overlap(.; $keys));

# The words of a client name after its first, the program's own, as the auth service reads them
# (natscallout's namesWord): whitespace-separated, in any order.
def later_words: (if type == "string" then . else "" end) | [splits("\\s+")] | map(select(length > 0)) | .[1:];
def names_selection_ttl: any(later_words[]; . == "selection-ttl");
# name_builds are the commits of the legion@<commit> words after a name's first.
def name_builds: [later_words[] | select(test("^legion@[0-9a-f]{40}$")) | ltrimstr("legion@")];

# epoch is a connection's start time, as nats-server writes it (RFC 3339, its fraction of a second
# and its zone optional), in seconds, or null for any other text.
def epoch:
  if type != "string" then null
  else [capture("^(?<base>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?<frac>\\.[0-9]+)?(?<zone>Z|[+-][0-9]{2}:[0-9]{2})$")
      | ((.base + "Z") | fromdateiso8601)
        + (if .frac then ("0" + .frac | tonumber) else 0 end)
        - (if .zone == "Z" then 0
           else ((.zone[1:3] | tonumber) * 3600 + (.zone[4:6] | tonumber) * 60) * (if .zone[0:1] == "-" then -1 else 1 end) end)]
    | first
  end;

# classify($users; $kinds) classes one connection of /connz?auth=true by the user its server
# authorized it as: {class: writer|other, identity, static (an auth.conf user's name)}, or {class:
# unknown|foreign, why}. A user the auth service answered is its <kind>/<id>, classed by $kinds; a
# static nkey user is its public key, classed by its auth.conf user's permissions.
def classify($users; $kinds):
  (.authorized_user // "") as $u
  | if (.kind // "Client") != "Client" then
      {class: "foreign", why: "it is listed as a \(.kind | tostring) connection, not a client's: what connects behind it is on no server this read reads"}
    elif ($u | type) != "string" or $u == "" then {class: "unknown", why: "its server shows no user it authorized it as"}
    elif ($u | test("^U[A-Z0-9]{55}$")) then
      ([$users[] | select(.nkey == $u)] | first) as $s
      | if $s == null then {class: "unknown", why: "it is authorized as the nkey user \($u), which is no user of the auth.conf given"}
        else {class: (if $s.permissions | writes_keys then "writer" else "other" end), identity: "auth.conf user \($s.name)", static: $s.name} end
    elif ($u | test("^[a-z][a-z-]*/.")) then
      ($u | split("/")[0]) as $kind
      | (if $kind == "session" then $kinds.session else ($kinds.kinds // {})[$kind] end) as $writes
      | if $writes == true then {class: "writer", identity: $u}
        elif $writes == false then {class: "other", identity: $u}
        else {class: "unknown", why: "it is authorized as \($u), of the kind \($kind), which lib/selection-ttl-cutoff-writer-kinds.json does not classify"} end
    else {class: "unknown", why: "it is authorized as \($u), which is neither an nkey user's key nor an auth service user's <kind>/<id>"} end;

# who names one classed connection in a line.
def who: "\(.pod) cid \(.cid) named \(.name // "" | tojson) (\(.identity // .authorized_user // "no user"))";

# reading_id is the one server id a whole reading's pages, /routez and /leafz name, or null when
# they name more than one: the server restarted while it was read.
def reading_ids: [.connz[]?.server_id, .routez.server_id?, .leafz.server_id?] | unique;
def reading_id: reading_ids as $ids | if ($ids | length) == 1 and ($ids[0] | type) == "string" then $ids[0] else null end;

# paging_problem is why a whole reading's /connz pages are not one reading of its list, or null:
# each page after the first must begin at the last connection of the page before, the one the
# script asked it from, and the last must reach the server's count.
def paging_problem:
  .connz as $pages
  | if ($pages | length) == 0 then "its /connz answered no page"
    elif $pages[0].offset != 0 then "its first /connz page begins at offset \($pages[0].offset), not 0"
    elif ([$pages[].total] | unique | length) > 1 then
      "its count of connections changed between its /connz pages (\([$pages[].total] | unique | map(tostring) | join(" then "))), so its list changed while it was read; read again"
    else
      (first(range(1; $pages | length) as $i
          | $pages[$i - 1] as $p
          | $pages[$i] as $q
          | ($p.offset + ($p.connections | length) - 1) as $want
          | if $q.offset != $want then "its /connz page at offset \($q.offset) does not begin at the last connection of the page at offset \($p.offset) (offset \($want))"
            elif ($q.connections[0].cid // null) != ($p.connections[-1].cid // null) then
              "its /connz page at offset \($q.offset) begins with connection \($q.connections[0].cid // "none"), not \($p.connections[-1].cid // "none"), the last of the page before: its list moved between the two pages and a connection may have been passed over; read again"
            else empty end) // null) as $moved
      | ($pages | last) as $last
      | if $moved != null then $moved
        elif $last.offset + ($last.connections | length) < $last.total then
          "its /connz was not read to its end: \($last.offset + ($last.connections | length)) of \($last.total) connections"
        else null end
    end;

# route_findings($pods; $ids; $set; $ord) are a whole reading's findings of its /routez: every route
# must be to a pod of the StatefulSet, by that pod's name and by the id that pod answered with at
# the same read ($ids, pod to id).
def route_findings($pods; $ids; $set; $ord):
  .pod as $pod
  | if (.routez | type) != "object" or (.routez.routes // [] | type) != "array" then {unknown: "\($ord) read: pod \($pod)'s /routez is no list of routes"}
    elif .routez.server_name != $pod then
      {unknown: "\($ord) read: pod \($pod) answers as server \(.routez.server_name | tojson), not by its own name, so its routes cannot be held to the StatefulSet's pods"}
    else (.routez.routes // [])[]
      | .remote_name as $peer
      | if (any($pods[]; . == $peer) | not) then
          {fail: "\($ord) read: server \($pod) has a route to server \($peer | tojson) (\(.ip // "?"):\(.port // "?"), id \(.remote_id // "?")), which is no pod of the StatefulSet \($set): a server outside it can hold connections this read does not see"}
        elif $ids[$peer] != null and $ids[$peer] != .remote_id then
          {unknown: "\($ord) read: server \($pod)'s route to \($peer) names the id \(.remote_id // "none"), and \($peer) answered as \($ids[$peer]): a server changed while it was read; read again"}
        else empty end
    end;

# leaf_findings($ord) are a whole reading's findings of its /leafz: a hub server with a leaf node
# fails the read.
def leaf_findings($ord):
  .pod as $pod
  | if (.leafz | type) != "object" or (.leafz.leafs // [] | type) != "array" then {unknown: "\($ord) read: pod \($pod)'s /leafz is no list of leaf nodes"}
    elif (.leafz.leafnodes // 0) > 0 or (.leafz.leafs // [] | length) > 0 then
      {fail: "\($ord) read: server \($pod) has \([(.leafz.leafnodes // 0), (.leafz.leafs // [] | length)] | max) leaf node connection(s) (\([.leafz.leafs[]? | "\(.name // .account // "?") at \(.ip // "?"):\(.port // "?")"] | join(", "))): what connects behind a leaf node is on no server this read reads"}
    else empty end;

# reading_connections($users; $kinds) are a whole reading's connections, each once (a page repeats
# the last connection of the page before), each with its pod, read and server id and classed.
def reading_connections($users; $kinds):
  .pod as $pod
  | .r as $r
  | reading_id as $id
  | [.connz[].connections[]] | unique_by(.cid)
  | map(. + {pod: $pod, r: $r, server_id: $id} + classify($users; $kinds));

def auth_of: if (.auth | type) == "string" and .auth != "" then .auth | auth_conf else {error: {why: "it is empty"}} end;
def readings_of: [.reads | to_entries[] | .key as $r | (.value // [])[] | . + {r: $r}];
def connections_of($users): .kinds as $kinds | [readings_of[] | select(.error == null) | reading_connections($users; $kinds)[]];

# writer_findings($in) are one writer connection's findings: its name must hold selection-ttl and
# exactly one build, which GitHub's compare judged at or after the TTL commit; and at the final read,
# it must have opened after the switch.
def writer_findings($in):
  who as $who
  | (.name | name_builds) as $builds
  | (if (.name | names_selection_ttl) then empty
     else {fail: "writer \($who) names no selection-ttl: its build may write a record of \(bucket) with no Nats-TTL"} end),
    (if ($builds | length) == 0 then {fail: "writer \($who) names no legion@<commit> build after its first word"}
     elif ($builds | length) > 1 then {fail: "writer \($who) names \($builds | length) builds, so the one it runs cannot be read"}
     else ($in.builds[$builds[0]] // {verdict: "unknown", detail: "its build was not judged"}) as $v
       | if $v.verdict == "pass" then empty
         elif $v.verdict == "fail" then {fail: "writer \($who) runs legion@\($builds[0]): \($v.detail)"}
         else {unknown: "writer \($who) runs legion@\($builds[0]), which could not be judged against \($in.ttl_commit): \($v.detail)"} end
     end),
    (if $in.mode != "final" then empty
     else (.start | epoch) as $start
       | if $start == null then {unknown: "writer \($who) shows no start time that can be read (\(.start | tojson))"}
         elif $start <= $in.switched_at then
           {fail: "writer \($who) opened at \(.start), not after the switch at \($in.switched_text): it may hold a grant the auth service answered before the setting was on"}
         else empty end
     end);

def judgement:
  . as $in
  | ["first", "second"] as $ordinal
  | ($in.set.pods // []) as $pods
  | "\($in.namespace)/\($in.statefulset)" as $set
  | auth_of as $auth
  | ($auth.users // []) as $users
  | readings_of as $readings
  | [$readings[] | select(.error == null)] as $whole
  | [$whole[] | {pod, r, id: reading_id}] as $idrows
  | connections_of($users) as $conns
  | [$conns[] | select(.class == "writer")] as $writersread
  | ($writersread | unique_by([.server_id, .cid])) as $writers
  | ([$conns[] | select(.class != "writer" and .class != "other")] | unique_by([.server_id, .cid])) as $unclassed
  | [
      # The StatefulSet's pods, each read at each of the two reads.
      (if $in.set.error then {unknown: $in.set.error}
       elif ($pods | length) == 0 then {unknown: "the StatefulSet \($set) has no pod"}
       else empty end),
      ($pods[] as $pod | range(0; 2) as $r
        | if any($readings[]; .pod == $pod and .r == $r) then empty else {unknown: "\($ordinal[$r]) read: pod \($pod) was not read"} end),
      ($readings[] | select(.error != null) | {unknown: "\($ordinal[.r]) read: pod \(.pod): \(.error)"}),
      # Each whole reading: one server id, its pages one reading of its list, its routes and leafs.
      ($whole[] | . as $w | $ordinal[$w.r] as $ord | $w.pod as $pod
        | ([$idrows[] | select(.r == $w.r and .id != null) | {key: .pod, value: .id}] | from_entries) as $ids
        | (if ($w | reading_id) == null then
             {unknown: "\($ord) read: pod \($pod) answered as more than one server id while it was read (\($w | reading_ids | map(tostring) | join(", "))): it restarted; read again"}
           else empty end),
          (($w | paging_problem) as $problem | if $problem == null then empty else {unknown: "\($ord) read: pod \($pod): \($problem)"} end),
          ($w | route_findings($pods; $ids; $set; $ord)),
          ($w | leaf_findings($ord))),
      # The two reads agree: each pod the same server, and the same writer connections open, read on
      # the pods both reads read whole (a pod one read could not read is UNKNOWN above).
      ($pods[] as $pod
        | ([$idrows[] | select(.pod == $pod and .r == 0) | .id] | first) as $a
        | ([$idrows[] | select(.pod == $pod and .r == 1) | .id] | first) as $b
        | if $a != null and $b != null and $a != $b then
            {unknown: "pod \($pod) answered as server \($a) at the first read and as \($b) at the second: it restarted between the reads; read again"}
          else empty end),
      ([$pods[] | . as $p | select(any($idrows[]; .pod == $p and .r == 0) and any($idrows[]; .pod == $p and .r == 1))] as $agreed
        | ([$writersread[] | select(.r == 0) | select(.pod as $p | any($agreed[]; . == $p)) | "\(.server_id) cid \(.cid)"] | unique) as $one
        | ([$writersread[] | select(.r == 1) | select(.pod as $p | any($agreed[]; . == $p)) | "\(.server_id) cid \(.cid)"] | unique) as $two
        | if $one != $two then
            {unknown: "the two reads list different writer connections (only at the first: \($one - $two | if length == 0 then "none" else join(", ") end); only at the second: \($two - $one | if length == 0 then "none" else join(", ") end)): a writer connected or left while it was read; read again"}
          else empty end),
      # Every connection classed, and every writer on the TTL build.
      ($unclassed[] | if .class == "foreign" then {fail: "connection \(who): \(.why)"} else {unknown: "connection \(who): \(.why)"} end),
      ($writers[] | writer_findings($in)),
      (if ($whole | length) > 0 and ($writers | length) == 0 then
         {unknown: "no writer connection is open on any server read, and a read that sees no writer passes none"}
       else empty end),
      # The final read: an hour after the switch.
      (if $in.mode == "final" and ($in.started_at - $in.switched_at) < 3600 then
         {fail: "the read began \($in.started_at - $in.switched_at | floor) s after the switch at \($in.switched_text), less than the hour a user the auth service answered before it may keep its grant; read again from \($in.switched_at + 3600 | floor | todate)"}
       else empty end),
      # The static users, which skip the auth service.
      (if $auth.error then
         {unknown: "the auth.conf given (--auth-conf) is not the hub's auth.conf as infra/core renders it, so its static users cannot be read: \(if $auth.error.line then "its line \($auth.error.line) \($auth.error.why)" else "\($auth.error.why)\(if $auth.error.names then " " + ($auth.error.names | join(", ")) else "" end)" end)"}
       else empty end),
      ($users[] | select(.permissions | writes_keys) | . as $s
        | ([$conns[] | select(.static == $s.name)] | unique_by([.server_id, .cid]) | map(who)) as $using
        | (if ($using | length) > 0 then "connected now as \($using | join("; "))" else "not connected at either read" end) as $use
        | if $in.mode == "final" then
            {fail: "auth.conf user \($s.name) (\($s.nkey)) can write the keys of \(bucket): a static user skips the auth service, so the setting never holds it to selection-ttl; remove it, narrow its allow list or move it onto the auth service as approved, then read again; \($use)"}
          else {static: "auth.conf user \($s.name) (\($s.nkey)) can write the keys of \(bucket); \($use)"} end)
    ] as $findings
  | (if any($findings[]; .fail) then "fail" elif any($findings[]; .unknown) then "unknown" else "pass" end) as $verdict
  | ([$writers[] | .name | name_builds[]] | unique) as $builds
  | {verdict: $verdict,
     lines: ([$findings[] | if .fail then "FAIL: \(.fail)" elif .unknown then "UNKNOWN: \(.unknown)" else "STATIC WRITER: \(.static)" end]
       + (if $verdict != "pass" then []
          else ["PASS: both reads of the \($pods | length) server(s) of \($set) (\($pods | join(", "))) are whole and agree, every route is to one of them and none has a leaf node; the \($writers | length) writer connection(s) each name selection-ttl and a build at or after \($in.ttl_commit) (\($builds | map("legion@" + .) | join(", ")))"
            + (if $in.mode == "final" then ", each opened after the switch at \($in.switched_text), the read began \(($in.started_at - $in.switched_at) / 60 | floor) min after it, and no auth.conf user can write the keys of \(bucket)" else "" end)]
          end)
       | map(printable))};

if $stage == "builds" then
  (auth_of.users // []) as $users
  | [connections_of($users)[] | select(.class == "writer") | .name | name_builds[]] | unique[]
else judgement end
