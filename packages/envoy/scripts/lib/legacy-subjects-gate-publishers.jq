
def reaches_notifications:
  gsub("^\\s+|\\s+$"; "") as $p
  | ($p | split(".")) as $t
  | ($p | startswith("notifications.envoy.github_rate.") | not)
    and ($p == ">" or (($t | length) >= 2 and ($t[0] == "notifications" or $t[0] == "*")));

def covers_notifications: gsub("^\\s+|\\s+$"; "") | . == ">" or . == "*.>" or . == "notifications.>";

def can_publish_notifications:
  (.publish.allow // []) as $allow
  | (.publish.deny // []) as $deny
  | (($allow | length) == 0 or any($allow[]; gsub("\\s"; "") == "")) as $open
  | ($open or any($allow[]; reaches_notifications)) and (any($deny[]; covers_notifications) | not);

def pyjson:
  if type == "object" then "{" + (to_entries | sort_by(.key) | map((.key | tojson) + ": " + (.value | pyjson)) | join(", ")) + "}"
  elif type == "array" then "[" + (map(pyjson) | join(", ")) + "]"
  else tojson end;

def rendered_user:
  type == "object" and keys == ["nkey", "permissions"]
  and (.nkey | type == "string" and test("^U[A-Z0-9]{55}$"))
  and (.permissions | type == "object" and all(keys[]; . == "publish" or . == "subscribe")
    and all(.[]; type == "object" and all(keys[]; . == "allow" or . == "deny")
      and all(.[]; type == "array" and all(.[]; type == "string"))));

def rendered_crossing:
  (ltrimstr("      ") | try fromjson catch null)
  | type == "object" and (has("service") != has("stream"))
    and (keys - ["accounts", "prefix", "response_threshold", "response_type", "service", "stream", "to"] == []);

def auth_conf:
  "U[A-Z0-9]{55}" as $user_key
  | ["^    issuer: \"[A-Z0-9]{56}\"$", "^    auth_users: \\[(\"\($user_key)\"(, \"\($user_key)\")*)?\\]$", "^    xkey: \"[A-Z0-9]{56}\"$"] as $callout_lines
  | "^no_auth_user: \"\($user_key)\"$|^ping_interval: \"[0-9]+[a-z]+\"$|^ping_max: [0-9]+$" as $tail_line
  | "^server_tags: \\[\"envoy-private-projects\"\\]$" as $private_tag
  | "^server_tags: \\[(\"envoy-private-projects\", )?\"envoy-layout-session\"\\]$" as $step_tag
  | split("\n") as $lines
  | reduce range(0; $lines | length) as $i ({state: "header", users: [], name: null, accounts: false, tagged: false, callout: false, error: null};
      if .error != null then .
      else
        $lines[$i] as $l
        | {line: ($i + 1), text: $l} as $at
        | if .state == "header" then
            if $l == "authorization {" then .state = "block"
            elif $l == "accounts {" then .state = "accounts" | .accounts = true
            elif $l == "" or ($l | startswith("#")) then .
            else .error = $at + {why: "comes before its authorization block"} end
          elif .state == "accounts" then
            if $l | startswith("  # ") then .
            elif $l | test("^  (\"\\$G\"|[A-Z][A-Z_]*) \\{$") then .state = "account"
            elif $l == "}" then .state = "accounts_end"
            else .error = $at + {why: "is no account of its accounts block"} end
          elif .state == "account" then
            if $l == "    jetstream: enabled" then .
            elif $l == "    exports: [" or $l == "    imports: [" then .state = "crossings"
            elif $l == "  }" then .state = "accounts"
            else .error = $at + {why: "is no line of an account as the rendering writes it, which names no user there"} end
          elif .state == "crossings" then
            if $l == "    ]" then .state = "account"
            elif ($l | startswith("      {")) and ($l | rendered_crossing) then .
            else .error = $at + {why: "is no crossing of its account"} end
          elif .state == "accounts_end" then
            if $l == "authorization {" then .state = "block" else .error = $at + {why: "follows its accounts block"} end
          elif .state == "block" then
            if $l == "  users: [" then .state = "users" else .error = $at + {why: "is not its users list"} end
          elif .state == "users" then
            if .name == null and ($l | startswith("    # ")) then .name = ($l | ltrimstr("    # "))
            elif .name != null and ($l | startswith("    {")) then
              ($l | ltrimstr("    ") | try fromjson catch null) as $u
              | if ($u | rendered_user) and "    \($u | pyjson)" == $l then
                  .users += [{name: .name, nkey: $u.nkey, permissions: $u.permissions}] | .name = null
                else .error = $at + {why: "is no user's JSON object as the rendering writes it: the keys nkey and permissions, publish and subscribe, allow and deny, each once, sorted and unescaped"} end
            elif .name == null and $l == "  ]" then .state = "users_end"
            else .error = $at + {why: "is no user's name or object of its users list"} end
          elif .state == "users_end" then
            if $l == "  auth_callout {" then .state = "callout" | .callout = true | .callout_line = 0
            elif $l == "}" then .state = "tail"
            else .error = $at + {why: "follows its users list"} end
          elif .state == "callout" then
            .callout_line as $n
            | if $n < ($callout_lines | length) and ($l | test($callout_lines[$n])) then .callout_line += 1
              elif $n == ($callout_lines | length) and $l == "  }" then .state = "callout_end"
              else .error = $at + {why: "is no line of its auth_callout block"} end
          elif .state == "callout_end" then
            if $l == "  timeout: 2" then .state = "timeout"
            elif $l == "}" then .state = "tail"
            else .error = $at + {why: "follows its auth_callout block"} end
          elif .state == "timeout" then
            if $l == "}" then .state = "tail" else .error = $at + {why: "follows its authorization timeout"} end
          else
            if $l == "" or ($l | startswith("#")) or ($l | test($tail_line)) then .
            elif ((if .accounts then $step_tag else $private_tag end) as $tag | $l | test($tag)) then .tagged = true
            else .error = $at + {why: "follows its authorization block"} end
          end
      end)
  | if .error != null then {error: .error}
    elif .state != "tail" then {error: {why: "it ends inside its accounts or authorization block"}}
    elif .accounts and (.tagged | not) then {error: {why: "it declares accounts and no server_tags line names their step"}}
    elif (.users | map(.name) | length) != (.users | map(.name) | unique | length) then
      {error: {why: "two of its users share a name:", names: (.users | group_by(.name) | map(select(length > 1) | .[0].name))}}
    else {users: .users, callout: .callout} end;

def nats_services:
  [splits("\\s+") | select(length > 0)] as $entries
  | "^(?<kind>[a-z][a-z-]*)/(?<machine>[^/=\\s]+)/(?<scope>[^/=\\s]+)=(?<account>[^=\\s]+)(?:=[a-z0-9-]{1,64}(?:,[a-z0-9-]{1,64})*)?$" as $form
  | ([$entries[] | select(test($form) | not)] | first) as $bad
  | if $bad != null then {error: {entry: $bad}}
    else {entries: [$entries[] | capture($form) | {kind, identity: "\(.kind)/\(if .machine == "-" then (.account | ltrimstr("google:")) else .machine end)"}]} end;

def listener_verdict($lines; $key):
  ([$lines[] | select(startswith("GATE SHUT: \($key) "))] | first) as $shut
  | ([$lines[] | select(startswith("UNKNOWN: \($key): "))] | first) as $unknown
  | ([$lines[] | select(startswith("PASS: \($key) runs "))] | first) as $pass
  | if $shut then {verdict: "shut", line: $shut}
    elif $unknown then {verdict: "unknown", line: $unknown}
    elif $pass then {verdict: "pass", line: $pass}
    else {verdict: "unknown", line: "the census of listener pins printed no line for \($key)"} end;
