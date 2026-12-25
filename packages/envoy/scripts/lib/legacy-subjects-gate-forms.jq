def hex2: [(. / 16 | floor), (. % 16)] | map(. as $n | "0123456789abcdef"[$n:$n + 1]) | add;

def masked_userinfo: if contains(":") then (split(":")[0]) + ":***" else "***" end;

def printable: tostring
  | gsub("(?<s>[A-Za-z][A-Za-z0-9+.-]*://)(?<i>[^\\s/@,]*)@"; "\(.s)\(.i | masked_userinfo)@")
  | gsub("(?<c>[[:cntrl:]])"; "\\x" + (.c | explode[0] | hex2));

def issue_filter_matches($lead):
  (if (.[-1] // "") == ">" then {fixed: .[:-1], open: true} else {fixed: ., open: false} end) as $f
  | ($f.open or ($f.fixed | length) >= ($lead | length) + 2)
    and all(range(0; $f.fixed | length); . as $i
      | $f.fixed[$i] as $t
      | ($lead[$i] // "type") as $class
      | $t == "*"
        or ($class == "key" and ($t | contains("-")))
        or ($class == "project" and ($t | test("^[A-Z][A-Z0-9]{1,9}$")))
        or ($class == "type" and ($t | contains("-") | not)));

def family_token($name): . == $name or . == "*";

def issue_family_rest:
  split(".") as $t
  | if ($t | length) >= 3 and ($t[0] | family_token("notifications")) and ($t[1] | family_token("dispatch"))
      and ($t[2] | family_token("issue"))
    then $t[3:] else null end;

def issue_old:
  issue_family_rest as $t
  | $t != null
    and (($t[0] // "" | contains("-"))
      or (($t | issue_filter_matches(["key"])) and ($t | issue_filter_matches(["project", "key"]) | not)));

def agent_role_old:
  split(".") as $t
  | ($t | length) == 3 and ($t[0] | family_token("notifications"))
    and ($t[1] == "agent" or $t[1] == "role" or $t[1] == "*") and $t[2] != ">";

def kept_old:
  split(".") as $t
  | ($t | length) == 5 and ($t[0] | family_token("notifications")) and ($t[1] | family_token("envoy"))
    and ($t[2] | family_token("kept")) and ($t[3] == "role" or $t[3] == "cursor" or $t[3] == "*") and $t[4] != ">";

def old_form:
  if startswith("notifications.envoy.exceptions.") then ltrimstr("notifications.envoy.exceptions.") | old_form
  else issue_old or agent_role_old or kept_old
  end;

def role_project:
  if startswith("legion-") then
    (ltrimstr("legion-") | split("-")) as $p
    | if ($p | length) >= 2 and ($p[1:] | join("-")) != "" and ($p[0] | test("^[a-z0-9]+$"))
        and ($p[0] | ascii_upcase | test("^[A-Z][A-Z0-9]{1,9}$"))
      then $p[0] | ascii_upcase else "_" end
  else "_" end;

def twin_slot:
  def role_owner: if . == "*" or . == ">" then null else role_project | if . == "_" then null else . end end;
  split(".") as $t
  | if startswith("notifications.envoy.exceptions.") then
      (ltrimstr("notifications.envoy.exceptions.") | twin_slot) as $s
      | if $s == null then null else {at: ($s.at + 3), project: $s.project} end
    elif issue_old then
      {at: 3, project: ($t[3] // "" | if test("^[A-Z][A-Z0-9]{1,9}-[0-9]+$") then split("-")[0] else null end)}
    elif agent_role_old then {at: 2, project: (if $t[1] == "role" then $t[2] | role_owner else null end)}
    elif kept_old then {at: 4, project: ($t[4] | role_owner)}
    else null
    end;

def has_twin($filters):
  twin_slot as $s
  | split(".") as $a
  | $s != null
    and any($filters[]; split(".") as $b
      | ($b | length) == ($a | length) + 1
        and $b[:$s.at] == $a[:$s.at] and $b[$s.at + 1:] == $a[$s.at:]
        and ($b[$s.at] == "*" or ($s.project != null and $b[$s.at] == $s.project)));

def build_token:
  if type != "string" then null
  else split(" ") as $w
    | (if ($w | length) > 1 and $w[-1] == "privacy-required" then $w[-2] else $w[-1] // "" end) as $t
    | if ($t | test("^legion@[0-9a-f]{40}$")) or ($t | test("^@sjawhar/(pi-envoy|claude-envoy|codex-envoy)@[0-9]+\\.[0-9]+\\.[0-9]+$")) then $t else null end
  end;
