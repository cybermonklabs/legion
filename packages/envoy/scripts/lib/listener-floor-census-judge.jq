include "legacy-subjects-gate-forms";

def has_unreadable_chars: test("[[:cntrl:]]") or contains("\ufffd");

def is_int: type == "number" and (floor == .);

def is_rfc3339:
  if type != "string" or has_unreadable_chars then false
  else ((try capture("^(?<y>[0-9]{4})-(?<m>[0-9]{2})-(?<d>[0-9]{2})[Tt](?<H>[0-9]{2}):(?<M>[0-9]{2}):(?<S>[0-9]{2})(\\.[0-9]+)?(?<tz>[Zz]|[+-](?<oh>[0-9]{2}):(?<om>[0-9]{2}))$") catch null) // null) as $t
    | if $t == null then false
      else ($t.y | tonumber) as $y
        | ($t.m | tonumber) as $m
        | ($t.d | tonumber) as $d
        | ($t.H | tonumber) as $H
        | ($t.M | tonumber) as $M
        | ($t.S | tonumber) as $S
        | (($y % 4 == 0 and $y % 100 != 0) or ($y % 400 == 0)) as $leap
        | ([31, (if $leap then 29 else 28 end), 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][$m - 1] // 0) as $max_d
        | ($m >= 1 and $m <= 12)
          and ($d >= 1 and $d <= $max_d)
          and ($H >= 0 and $H <= 23)
          and ($M >= 0 and $M <= 59)
          and ($S >= 0 and $S <= 60)
          and (if $t.oh == null then true
               else (($t.oh | tonumber) <= 23 and ($t.om | tonumber) <= 59)
               end)
      end
  end;

def last_nonempty_line: split("\n") | map(select(length > 0)) | last;

def legion_build:
  if type != "string" or has_unreadable_chars then null
  else split(" ") as $w
    | (if ($w | length) > 1 and $w[-1] == "privacy-required" then $w[-2] else $w[-1] // "" end) as $t
    | if ($t | test("^legion@[0-9a-f]{40}$")) then $t else null end
  end;

def listener_kind:
  if (.authorized_user | type) == "string" and (.authorized_user | test("^(listener|webhook-listener|edge-listener)/"))
  then (.authorized_user | split("/")[0])
  else null
  end;

def is_callout:
  listener_kind == null
  and (.name | type) == "string"
  and (.name | test("^envoy-broker-callout($|[[:space:][:cntrl:]])"));

def listener_marker_problem:
  if . == null or . == "" then "names no listener-protocol marker"
  elif has_unreadable_chars then "name cannot be read"
  else split(" ") as $words
    | [range(0; $words | length) | select($words[.] | startswith("listener-protocol@"))] as $idx
    | if ($idx | length) == 0 then "names no listener-protocol marker"
      elif ($idx | length) > 1 then "more than one listener-protocol marker"
      else $idx[0] as $mi
        | $words[$mi] as $tok
        | ($tok | ltrimstr("listener-protocol@")) as $ver
        | if ($ver | test("^(0|[1-9][0-9]*)$") | not)
            or (($ver | length) > 19)
            or ((($ver | length) == 19) and ($ver > "9223372036854775807"))
          then "marker cannot be read (\($tok | printable))"
          elif $ver == "0" then "marker \($tok) is below listener-protocol@1"
          elif any($words[:$mi][]; test("^legion@[0-9a-f]{40}$")) then "listener-protocol marker appears behind its build"
          else null
          end
      end
  end;

. as $in
| ((if ($in.hub | type) == "object" and ($in.hub.name | type) == "string" and ($in.hub.name | length) > 0 and ($in.hub.name | has_unreadable_chars | not)
    then $in.hub.name else "unknown" end)) as $hub_label
| (if ($in.hub | type) == "object" and ($in.hub.servers | type) == "array"
      and ($in.hub.servers | length) > 0
      and all($in.hub.servers[]; type == "string" and length > 0 and (has_unreadable_chars | not))
      and (($in.hub.servers | length) == ($in.hub.servers | unique | length))
   then $in.hub.servers else null end) as $expected
| (if ($in.census | type) == "object" and ($in.census.lines | type) == "array" then $in.census.lines else null end) as $lines
| (if $lines == null then [] else [$lines[] | select(type == "object" and .leg == "census")] end) as $clines
| [
    (if ($in.timestamp | is_rfc3339 | not)
     then "HOLD: hub=\($hub_label) reason=timestamp is missing or not a valid RFC 3339 time"
     else empty end),
    (if ($in.stage | type) != "string" or ($in.stage != "pre" and $in.stage != "post")
     then "HOLD: hub=\($hub_label) reason=stage must be pre or post, got \($in.stage // "none" | printable)"
     elif $in.stage != $mode
     then "HOLD: hub=\($hub_label) reason=stage is \($in.stage | printable), not \($mode)"
     else empty end),
    (if ($in.hub | type) != "object" or ($in.hub.name | type) != "string" or ($in.hub.name | length) == 0 or ($in.hub.name | has_unreadable_chars)
     then "HOLD: hub=\($hub_label) reason=hub.name is missing or unreadable"
     else empty end),
    (if ($in.hub | type) == "object" and $in.hub.error != null and $in.hub.error != ""
     then "HOLD: hub=\($hub_label) reason=hub.error: \($in.hub.error | printable)"
     else empty end),
    (if $expected == null
     then "HOLD: hub=\($hub_label) reason=hub.servers must be a non-empty list of distinct server names"
     else empty end),
    (if ($in.census | type) != "object"
     then "HOLD: hub=\($hub_label) reason=census object is missing"
     else empty end),
    (if ($in.census | type) == "object" and $in.census.error != null and $in.census.error != ""
     then "HOLD: hub=\($hub_label) reason=census.error: \($in.census.error | printable)"
     else empty end),
    (if $lines == null or ($clines | length) == 0
     then "HOLD: hub=\($hub_label) reason=census holds no page"
     else empty end),
    (if $lines != null and (($lines | length) == 0 or (($lines | last | type) != "object") or ($lines | last | .leg != "end") or ($lines | last | .rc != 0))
     then "HOLD: hub=\($hub_label) reason=the census log ends before its last read"
     else empty end)
  ] as $meta_holds
| (if $expected == null or ($clines | length) == 0 then {holds: [], pages: []}
   else
     ([$clines[] | {
       line: .,
       arg: .arg,
       replies: (if (.out | type) == "string"
                 then (.out | split("\n") | map(select(length > 0) | try fromjson catch "no JSON"))
                 else ["no JSON"] end)
     }]) as $cpages
     | [$cpages[] | .line as $line | .arg as $arg | .replies as $replies
         | if ($line.rc | is_int | not) or $line.rc != 0 then
             "HOLD: hub=\($hub_label) page=\($arg | printable) reason=request exited \($line.rc | printable): \((($line.err // "") | last_nonempty_line) // "no error text" | printable)"
           elif ($line.err | type) == "string" and ($line.err | test("(?i)violation")) then
             "HOLD: hub=\($hub_label) page=\($arg | printable) reason=\(($line.err | last_nonempty_line) | printable)"
           elif ($arg | type) != "string" or ($arg | has_unreadable_chars) or ($arg | test("^(0|[1-9][0-9]*)$") | not) then
             "HOLD: hub=\($hub_label) page=\($arg | printable) reason=invalid page offset"
           elif any($replies[]; type != "object") then
             "HOLD: hub=\($hub_label) page=\($arg) reason=an answer is no JSON object"
           elif any($replies[]; .error != null) then
             "HOLD: hub=\($hub_label) page=\($arg) reason=server answered \([$replies[] | select(.error != null) | if (.error | type) == "object" then (.error.description // .error.code // "?") else .error end] | first | printable)"
           elif any($replies[];
             (.server | type) != "object"
             or (.server.name | type) != "string"
             or (.server.name | length) == 0
             or (.data | type) != "object"
             or (.data.total | is_int | not)
             or .data.total < 0
             or (.data.offset | is_int | not)
             or .data.offset < 0
             or (.data.connections | type) != "array"
             or any(.data.connections[]; type != "object" or (.cid | is_int | not) or .cid < 0 or (.name != null and (.name | type) != "string")))
           then
             "HOLD: hub=\($hub_label) page=\($arg) reason=an answer is no census of connections"
           else
             ([$replies[] | select(.data.offset != ($arg | tonumber))
               | "HOLD: hub=\($hub_label) server=\(.server.name | printable) page=\($arg) reason=server answered offset \(.data.offset), not \($arg)"][]),
             ([$replies[] | .server.name] as $answered
               | [$expected[] | select(. as $e | $answered | index($e) | not)] as $silent
               | ([$answered[] | select(. as $a | $expected | index($a) | not)] | unique) as $strangers
               | (if ($silent | length) > 0 then "HOLD: hub=\($hub_label) page=\($arg) reason=hub server(s) \($silent | map("\"\(. | printable)\"") | join(", ")) did not answer" else empty end),
                 (if ($strangers | length) > 0 then "HOLD: hub=\($hub_label) page=\($arg) reason=server(s) \($strangers | map("\"\(. | printable)\"") | join(", ")), which hub.servers does not name, answered" else empty end),
                 (if ($answered | length) != ($answered | unique | length) then "HOLD: hub=\($hub_label) page=\($arg) reason=a hub server answered twice" else empty end))
           end] as $page_holds
     | {holds: $page_holds, pages: $cpages}
   end) as $page_check
| (if ($meta_holds | length) > 0 or ($page_check.holds | length) > 0 then
     {verdict: "hold", lines: ($meta_holds + $page_check.holds)}
   else
     ([$page_check.pages[] | .replies[]] | group_by(.server.name)) as $by_server
     | [$by_server[] | sort_by(.data.offset) as $ps | $ps[0].server.name as $srv
         | ([$ps[].data.total] | unique) as $totals
         | ([$ps[] | .server.id | strings] | unique) as $ids
         | (if ($totals | length) > 1
            then "HOLD: hub=\($hub_label) server=\($srv | printable) reason=counted \($totals | map(tostring) | join(" then ")) connections between pages"
            else empty end),
           (if ($ids | length) > 1
            then "HOLD: hub=\($hub_label) server=\($srv | printable) reason=server restarted between pages"
            else empty end),
           (if $ps[0].data.offset != 0
            then "HOLD: hub=\($hub_label) server=\($srv | printable) reason=first page starts at offset \($ps[0].data.offset), not offset 0"
            else empty end),
           (if ([$ps[].data.offset] | length) != ([$ps[].data.offset] | unique | length)
            then "HOLD: hub=\($hub_label) server=\($srv | printable) reason=duplicate page offset"
            else empty end),
           (if ($totals | length) == 1 then
              $totals[0] as $total
              | (range(1; $ps | length) as $i
                  | $ps[$i - 1] as $p
                  | $ps[$i] as $q
                  | select($p.data.offset + ($p.data.connections | length) < $total)
                  | ($p.data.offset + ($p.data.connections | length) - 1) as $want
                  | if ($p.data.connections | length) < 2 or $q.data.offset != $want then
                      "HOLD: hub=\($hub_label) server=\($srv | printable) reason=page at offset \($q.data.offset) does not start at offset \($want)"
                    elif ($q.data.connections[0].cid // null) != $p.data.connections[-1].cid then
                      "HOLD: hub=\($hub_label) server=\($srv | printable) reason=page at offset \($q.data.offset) begins with connection \($q.data.connections[0].cid // "none"), not \($p.data.connections[-1].cid)"
                    else empty end),
                (([$ps[] | if (.data.connections | length) > 0 then .data.offset + (.data.connections | length) else 0 end] | max // 0) as $max_end
                  | if $max_end < $total then
                      "HOLD: hub=\($hub_label) server=\($srv | printable) reason=server \($srv | printable) was not read to its end (read \($max_end) of \($total))"
                    elif $max_end > $total then
                      "HOLD: hub=\($hub_label) server=\($srv | printable) reason=server \($srv | printable) page end \($max_end) exceeds total \($total)"
                    else
                      ([$ps[].data.connections[]] | unique_by(.cid) | length) as $distinct
                      | if $distinct != $total then
                          "HOLD: hub=\($hub_label) server=\($srv | printable) reason=read \($distinct) distinct of the \($total) connections"
                        else empty end
                    end)
            else empty end)] as $paging_holds
     | if ($paging_holds | length) > 0 then
         {verdict: "hold", lines: $paging_holds}
       else
         ([$page_check.pages[] | .replies[] | .server.name as $srv | .data.connections[] | . + {server: $srv}] | unique_by([.server, .cid])) as $conns
         | [$conns[] | select((.authorized_user | type) != "string" or (.authorized_user | length) == 0)
             | "HOLD: hub=\($hub_label) server=\(.server | printable) cid=\(.cid) kind=unknown build=\((.name | legion_build) // "none") name=\((.name // "") | printable) reason=connection carries no authorized_user"] as $no_user_holds
         | [$conns[] | select(is_callout)] as $callouts
         | [$conns[] | select(listener_kind != null) | . + {kind: listener_kind}] as $listeners
         | (if ($callouts | length) == 0 then
              ["HOLD: hub=\($hub_label) kind=envoy-broker-callout reason=census lists no envoy-broker-callout connection"]
            else
              [$callouts[] | . as $c
                | if ($c.name | has_unreadable_chars) then
                    "HOLD: hub=\($hub_label) server=\($c.server | printable) cid=\($c.cid) kind=envoy-broker-callout build=none name=\($c.name | printable) reason=name cannot be read"
                  else ($c.name | legion_build) as $b
                    | if $b == null then
                        "HOLD: hub=\($hub_label) server=\($c.server | printable) cid=\($c.cid) kind=envoy-broker-callout build=none name=\($c.name | printable) reason=names no build"
                      else ($builds[$b] // {relation: "missing", detail: "is no commit of the repository"}) as $v
                        | if ($mode == "pre" and $v.relation != "below") or ($mode == "post" and $v.relation != "equal" and $v.relation != "above") then
                            "HOLD: hub=\($hub_label) server=\($c.server | printable) cid=\($c.cid) kind=envoy-broker-callout build=\($b) name=\($c.name | printable) reason=\($v.detail)"
                          else empty end
                      end
                  end]
            end) as $callout_holds
         | [$listeners[] | . as $c | ($c.name | listener_marker_problem) as $why
             | select($why != null)
             | "HOLD: hub=\($hub_label) server=\($c.server | printable) cid=\($c.cid) kind=\($c.kind) user=\($c.authorized_user | printable) build=\(($c.name | legion_build) // "none") name=\(($c.name // "") | printable) reason=\($why)"] as $listener_holds
         | ($no_user_holds + $callout_holds + $listener_holds) as $conn_holds
         | if ($conn_holds | length) > 0 then
             {verdict: "hold", lines: $conn_holds}
           else
             {verdict: "pass", lines: ["PASS: hub=\($hub_label) mode=\($mode) floor_commit=\($floor_commit) servers=\($expected | length) callout_connections=\($callouts | length) listener_connections=\($listeners | length)"]}
           end
       end
   end)
