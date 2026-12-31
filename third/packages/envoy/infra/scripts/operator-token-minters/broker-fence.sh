# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order

guard_rights_prog="$(<"$LIB/guard-rights.jq")"
if { jq -r -c -L "$LIB" \
  --arg create "$CSR_CREATE" --arg signer "$CSR_SIGNER_PREFIX" --arg any "$CSR_ANY_SIGNER" \
  --arg rights_table "$RIGHTS_TABLE" --arg guarded "$GUARDED_LINES" --arg db_secret "$DB_SECRET" \
  'include "rec";
  ., ([.namespace, .account, .prefix] | @tsv),
  ([.objects[] | select(.kind == "ValidatingAdmissionPolicy") | .name] | join(", ")),
  ([("validatingadmissionpolicies", "validatingadmissionpolicybindings") as $res
    | ("delete", "deletecollection")
    | {verb: ., group: "admissionregistration.k8s.io", resource: $res, sub: "", ns: "", name: "", why: "which removes the broker'"'"'s pod fence",
       label: "\(.) \($res).admissionregistration.k8s.io cluster-wide, which removes the broker'"'"'s pod fence"}
    | . + {key: "\(.verb)|\(.group)|\(.resource)|\(.sub)|\(.ns)|\(.name)"}] as $fence_write
   | [("mutatingwebhookconfigurations", "validatingwebhookconfigurations", "mutatingadmissionpolicies",
       "mutatingadmissionpolicybindings", "validatingadmissionpolicies", "validatingadmissionpolicybindings") as $res
      | ("create", "update", "patch")
      | {verb: ., group: "admissionregistration.k8s.io", resource: $res, sub: "", ns: "", name: "",
         label: "\(.) \($res).admissionregistration.k8s.io cluster-wide"}
      | . + {key: "\(.verb)|\(.group)|\(.resource)|\(.sub)|\(.ns)|\(.name)"}] as $admission_code
   | ([{verb: "create", group: "certificates.k8s.io", resource: "certificatesigningrequests", sub: "", ns: "", name: "", label: $create},
       (("update", "patch") | {verb: ., group: "certificates.k8s.io", resource: "certificatesigningrequests", sub: "approval", ns: "", name: "",
         label: "\(.) certificatesigningrequests/approval.certificates.k8s.io cluster-wide"}),
       ("kubernetes.io/kube-apiserver-client", "kubernetes.io/kube-apiserver-client-kubelet", "kubernetes.io/legacy-unknown", "kubernetes.io/*"
        | {verb: "approve", group: "certificates.k8s.io", resource: "signers", sub: "", ns: "", name: ., label: "\($signer)\(.) cluster-wide"}),
       {verb: "approve", group: "certificates.k8s.io", resource: "signers", sub: "", ns: "", name: "", label: $any}]
      | map(. + {key: "\(.verb)|\(.group)|\(.resource)|\(.sub)|\(.ns)|\(.name)"})) as $csr
   | [("nodeclient", "selfnodeclient")
      | {verb: "create", group: "certificates.k8s.io", resource: "certificatesigningrequests", sub: ., ns: "", name: "",
         label: "create certificatesigningrequests/\(.).certificates.k8s.io cluster-wide, which kube-controller-manager approves by itself"}
      | . + {key: "\(.verb)|\(.group)|\(.resource)|\(.sub)|\(.ns)|\(.name)"}] as $node_client
   | ($rights_table | split("\n") | map(select(length > 0) | split(" ")
      | {verb: .[0], group: (if .[1] == "-" then "" else .[1] end), resource: .[2],
         sub: (if .[3] == "-" then "" else .[3] end), scope: .[4]})) as $rows
   | [$rows[] | select(.scope != "cluster" and ((.verb == "patch" or .verb == "update") and .resource == "roles" | not))
      | {verb, group, resource, sub, named: (.scope == "named")}] as $table
   | ($guarded | ('"$guard_rights_prog"$'\n'')) as $guard_rights
   | ([$guarded | split("\n")[] | select(length > 0) | split("/") | {ns: .[0], sa: .[1]}] as $gpairs
      | [($gpairs[] as $p | $rows[]
          | {verb, group, resource, sub,
             ns: (if .scope == "cluster" then "" else $p.ns end),
             name: (if .scope == "named" then $p.sa else "" end)}),
         (if $db_secret != "" then ($db_secret | split("/")) as $ds
            | {verb: "get", group: "", resource: "secrets", sub: "", ns: $ds[0], name: $ds[1]}
          else empty end)]
      | map(. + {key: "\(.verb)|\(.group)|\(.resource)|\(.sub)|\(.ns)|\(.name)",
                 label: ("\(.verb) \(.resource)\(if .sub != "" then "/" + .sub else "" end)\(if .group != "" then "." + .group else "" end)"
                         + (if .name != "" then " " + .name else "" end) + (if .ns != "" then " in " + .ns else " cluster-wide" end))})
      | once_by_key) as $rights_db
   | ($rights_db + $guard_rights | once_by_key) as $rights_db_guard
   | ($rights_db_guard + $admission_code | once_by_key) as $code_base
   | $fence_write, $admission_code, $node_client, $table, $guard_rights, $rights_db, $rights_db_guard, $code_base)' \
  "$LIB/broker-fence.json" >"$WORK/broker-fence.lines"; } 2>"$WORK/broker-fence.err" && [ -s "$WORK/broker-fence.lines" ]; then
  {
    IFS= read -r FENCE_CONTRACT
    IFS=$'\t' read -r FENCE_NS FENCE_ACCOUNT FENCE_PREFIX
    IFS= read -r FENCE_POLICIES
    IFS= read -r FENCE_WRITE_RIGHTS
    IFS= read -r ADMISSION_CODE_RIGHTS
    IFS= read -r NODE_CLIENT_RIGHTS
    IFS= read -r TABLE_JSON
    IFS= read -r GUARD_RIGHTS
    IFS= read -r RIGHTS_DB
    IFS= read -r RIGHTS_DB_GUARD
    IFS= read -r CODE_BASE_RIGHTS
  } <"$WORK/broker-fence.lines"
else
  startup_status=$?
  jq -r -c '., ([.namespace, .account, .prefix] | @tsv),
  ([.objects[] | select(.kind == "ValidatingAdmissionPolicy") | .name] | join(", ")),
  [("validatingadmissionpolicies", "validatingadmissionpolicybindings") as $res
   | ("delete", "deletecollection")
   | {verb: ., group: "admissionregistration.k8s.io", resource: $res, sub: "", ns: "", name: "", why: "which removes the broker'"'"'s pod fence",
      label: "\(.) \($res).admissionregistration.k8s.io cluster-wide, which removes the broker'"'"'s pod fence"}
   | . + {key: ([.verb, .group, .resource, .sub, .ns, .name] | join("|"))}]' "$LIB/broker-fence.json" >"$WORK/broker-fence.lines"
  cat "$WORK/broker-fence.err" >&2
  exit "$startup_status"
fi
FENCE_PAIR="$FENCE_NS/$FENCE_ACCOUNT"
FENCE_GUARDED=false FENCE_DIRECT=true
for pair in "${GUARDED[@]}"; do
  if [ "$pair" = "$FENCE_PAIR" ]; then
    FENCE_GUARDED=true
  elif [ "${pair%%/*}" = "$FENCE_NS" ]; then
    FENCE_DIRECT=false
  fi
done
FENCE_DECLARED="" FENCE_DECLARED_WHY="the renders were not read" FENCE_CREDITED="" FENCE_LIVE_READ=false
CODE_PENDING=() CODE_PASS=""

no_credit() {
  local line="NO CREDIT $1: the broker's pod fence ($FENCE_POLICIES in $FENCE_NS) is not credited, so what it would refuse stays a finding: ${2//[$'\t\r\n']/ }"
  [ -z "${RECORDED[N$line]:-}" ] || return 0
  RECORDED[N$line]=1
  echo "$line"
}
fence_json() { jq -c -L "$LIB" --argjson direct "$FENCE_DIRECT" 'include "broker-fence"; fence_of($direct)' <<<"$FENCE_CONTRACT"; }
fence_spec_digest() {
  local sum
  sum="$(jq -S -c --arg kind "$2" --arg name "$3" '.objects[] | select(.kind == $kind and .name == $name) | .spec' "$1" | sha256sum)" || true
  SPEC_DIGEST="sha256:${sum%% *}"
}
fence_verdict() {
  local kind name want digest why="" sum
  FENCE_DIGEST="" FENCE_WHY=""
  case "$(jq -r .state "$1")" in
    read)
      while IFS=$'\t' read -r kind name want; do
        fence_spec_digest "$1" "$kind" "$name"
        digest="$SPEC_DIGEST"
        [ "$digest" = "$want" ] || why="${why:+$why; }the $kind $name's rules hash to $digest, not to the reviewed $want"
      done < <(jq -r '.objects[] | select(.digest != "") | [.kind, .name, .digest] | @tsv' "$1")
      if [ -n "$why" ]; then
        FENCE_WHY="in $2, $why"
      else
        sum="$(jq -S -c -L "$LIB" 'include "broker-fence"; fence_digest' "$1" | sha256sum)"
        FENCE_DIGEST="sha256:${sum%% *}"
      fi
      ;;
    absent) FENCE_WHY="$2 hold none of its policies and bindings" ;;
    *) FENCE_WHY="$(jq -r --arg where "$2" '"in \($where), " + ([.objects[] | select(.state != "read") | "the \(.kind) \(.name) \(.why)"] | join("; "))' "$1")" ;;
  esac
}
fence_declared() {
  [ "$FENCE_GUARDED" = true ] || return 0
  # shellcheck disable=SC2016 # renders_jq hands the program to jq, whose $contract it is
  if ! renders_jq "$WORK/fence-declared.err" -c -n -L "$LIB" --argjson contract "$FENCE_CONTRACT" \
    'include "rec"; include "broker-fence"; [inputs | objs] | fence_read($contract)' >"$WORK/fence-declared.json"; then
    FENCE_DECLARED_WHY="the renders could not be read for it: $(first_line "$WORK/fence-declared.err")"
    return 0
  fi
  fence_verdict "$WORK/fence-declared.json" "the renders"
  FENCE_DECLARED="$FENCE_DIGEST" FENCE_DECLARED_WHY="$FENCE_WHY"
}
fence_declared_json() { FENCE_DECLARED_JSON=null; [ -z "$FENCE_DECLARED" ] || FENCE_DECLARED_JSON="$(fence_json)" || true; }
fence_live() {
  local kube="$1" step="$2" resource missing="" held outside witness backends merged_st
  FENCE_CREDITED=""
  [ "$FENCE_GUARDED" = true ] || return 0
  FENCE_LIVE_READ=true
  if [ -z "$FENCE_DECLARED" ]; then
    no_credit "$step" "$FENCE_DECLARED_WHY"
    return 0
  fi
  for resource in validatingadmissionpolicies validatingadmissionpolicybindings; do
    grep -qxF -- "$resource.admissionregistration.k8s.io" "$WORK/admission-resources" 2>/dev/null || missing="${missing:+$missing and }$resource"
  done
  if [ -n "$missing" ] && [ -n "$ADMISSION_ERROR" ]; then
    unknown "$step" "the broker's pod fence ($FENCE_POLICIES) is unread, since the API server's discovery of admissionregistration.k8s.io is not whole, so nothing it refuses is credited"
    return 0
  elif [ -n "$missing" ]; then
    no_credit "$step" "the API server serves no $missing"
    return 0
  fi
  if ! kubectl --kubeconfig "$kube" get validatingadmissionpolicies.admissionregistration.k8s.io,validatingadmissionpolicybindings.admissionregistration.k8s.io \
    -o json >"$WORK/fence-objects.json" 2>"$WORK/fence-objects.err"; then
    unknown "$step" "the API server refused the list of admission policies and their bindings (it needs list on validatingadmissionpolicies and validatingadmissionpolicybindings), so the broker's pod fence ($FENCE_POLICIES) is unread and nothing it refuses is credited: $(first_line "$WORK/fence-objects.err")"
    return 0
  fi
  merged_st=0
  { jq -c -s -L "$LIB" --argjson contract "$FENCE_CONTRACT" \
    'include "rec"; include "broker-fence"; '"$LIST_JQ"'list_merged([objs] | fence_read($contract))' \
    "$WORK/fence-objects.json" >"$WORK/fence-live.json"; } 2>"$WORK/fence-live.err" || merged_st=$?
  if [ "$merged_st" -ne "$MERGED_OK" ] && { ! is_list "$WORK/fence-objects.json" "$WORK/fence-live.err" ||
    ! jq -c -L "$LIB" --argjson contract "$FENCE_CONTRACT" 'include "rec"; include "broker-fence"; [objs] | fence_read($contract)' \
      "$WORK/fence-objects.json" >"$WORK/fence-live.json" 2>"$WORK/fence-live.err"; }; then
    unknown "$step" "the API server's list of admission policies is not one JSON list, so the broker's pod fence is unread and nothing it refuses is credited: $(first_line "$WORK/fence-live.err")"
    return 0
  fi
  fence_verdict "$WORK/fence-live.json" "the cluster"
  if [ -z "$FENCE_DIGEST" ]; then
    no_credit "$step" "$FENCE_WHY"
    return 0
  fi
  if ! kubectl --kubeconfig "$kube" get pods -n "$FENCE_NS" -o json >"$WORK/fence-pods.json" 2>"$WORK/fence-pods.err"; then
    unknown "$step" "the API server refused the list of pods in $FENCE_NS (it needs list on pods there, container.pods.list on GKE), so whether a pod outside the broker's pod fence runs as $FENCE_ACCOUNT or takes its Secrets is unread and nothing the fence refuses is credited: $(first_line "$WORK/fence-pods.err")"
    return 0
  fi
  held="$({ [ "${DB_SECRET%%/*}" != "$FENCE_NS" ] || printf '%s\n' "${DB_SECRET#*/}"
    awk -F'\t' -v ns="$FENCE_NS" '$1 == ns { print $2 }' "$WORK/token-secrets.tsv"; } | jq -R -s -c 'split("\n") | map(select(length > 0))')"
  merged_st=0
  { jq -r -s -L "$LIB" --arg prefix "$FENCE_PREFIX" --arg account "$FENCE_ACCOUNT" --argjson secrets "$held" \
    'include "broker-fence"; '"$LIST_JQ"'list_merged(fence_pods($prefix; $account; $secrets))' \
    "$WORK/fence-pods.json" >"$WORK/fence-pods.rec"; } 2>"$WORK/fence-pods.err" || merged_st=$?
  if { [ "$merged_st" -ne "$MERGED_OK" ] && { ! is_list "$WORK/fence-pods.json" "$WORK/fence-pods.err" ||
    ! jq -r -L "$LIB" --arg prefix "$FENCE_PREFIX" --arg account "$FENCE_ACCOUNT" --argjson secrets "$held" \
      'include "broker-fence"; fence_pods($prefix; $account; $secrets)' "$WORK/fence-pods.json" >"$WORK/fence-pods.rec" 2>"$WORK/fence-pods.err"; }; } ||
    ! IFS="$US" read -r outside witness <"$WORK/fence-pods.rec"; then
    unknown "$step" "the API server's list of pods in $FENCE_NS is not one JSON list, so nothing the broker's pod fence refuses is credited: $(first_line "$WORK/fence-pods.err")"
    return 0
  fi
  if [ -n "$outside" ]; then
    no_credit "$step" "pods of $FENCE_NS run as $FENCE_ACCOUNT or take a Secret of the broker's under a name the fence's connect rule does not hold ($FENCE_PREFIX*): $outside"
    return 0
  fi
  if [ "$witness" -eq 0 ]; then
    no_credit "$step" "$FENCE_NS lists no pod named $FENCE_PREFIX* that runs as $FENCE_ACCOUNT, so its list of pods cannot be told from one that saw nothing"
    return 0
  fi
  if [ -z "$WEBHOOK_SERVICES" ]; then
    no_credit "$step" "the webhook configurations were not read (above), so whether a webhook's backend is in $FENCE_NS, where the fence does not refuse entry into it, is unknown"
    return 0
  fi
  backends="$(jq -r --arg ns "$FENCE_NS" '[.[] | select(.ns == $ns) | "\(.id) calls the Service \(.ns)/\(.name)"] | unique | join("; ")' <<<"$WEBHOOK_SERVICES")"
  if [ -n "$backends" ]; then
    no_credit "$step" "a webhook calls a Service in $FENCE_NS, whose pods the fence does not keep anyone from entering: $backends"
    return 0
  fi
  FENCE_CREDITED="$(jq -c -L "$LIB" --argjson direct "$FENCE_DIRECT" --arg declared "$FENCE_DECLARED" --arg live "$FENCE_DIGEST" --slurpfile read "$WORK/fence-live.json" \
    --argjson contract "$FENCE_CONTRACT" 'include "broker-fence";
    fence_of($direct) + {declared: $declared, live: $live, residual: $contract.residual,
         versions: ([$read[0].objects[] | {name, v: "\(.kind) \(.name) generation \(.generation) resourceVersion \(.resourceVersion)"}]
           | group_by(.name) | map({(.[0].name): (map(.v) | join("; "))}) | add)}' <<<"$FENCE_CONTRACT")"
}
declare -A CREDIT_FIELDS=()
RESIDUAL_FIELDS=""
credit() {
  local principal="${1//[$'\t\r\n']/ }" right="${2//[$'\t\r\n']/ }" resource="${3//[$'\t\r\n']/ }" granted="${4//[$'\t\r\n']/ }" policy="$5"
  local key="C$principal"$'\t'"$right" declared live
  [ -z "${RECORDED["$key"]:-}" ] || return 0
  RECORDED["$key"]=1
  [ -n "${CREDIT_FIELDS[$policy]+set}" ] ||
    CREDIT_FIELDS[$policy]="$(jq -r --arg p "$policy" '[.declared, "\(.live); \(.versions[$p])"] | @tsv' <<<"$FENCE_CREDITED")" || true
  IFS=$'\t' read -r declared live <<<"${CREDIT_FIELDS[$policy]}"
  CREDITS+=("$principal"$'\t'"$right"$'\t'"$resource"$'\t'"$granted"$'\t'"$policy"$'\t'"$declared"$'\t'"$live")
  echo "CREDIT $principal: $right, its use on $FENCE_PREFIX* pods refused by the ValidatingAdmissionPolicy $policy (bound Deny, failurePolicy Fail), declared and live alike"
  [ "${6:-}" != residual ] || residual_allowance "$1" "$2" "$3" "$4"
}
residual_allowance() {
  local principal="${1//[$'\t\r\n']/ }" right="${2//[$'\t\r\n']/ }" resource="${3//[$'\t\r\n']/ }" granted="${4//[$'\t\r\n']/ }"
  local key="R$principal"$'\t'"$right" text tracked
  [ -z "${RECORDED["$key"]:-}" ] || return 0
  RECORDED["$key"]=1
  [ -n "$RESIDUAL_FIELDS" ] ||
    RESIDUAL_FIELDS="$(jq -r '.residual | [(.text // "" | gsub("[\t\r\n]"; " ")), (.tracked_by // "")] | @tsv' <<<"$FENCE_CREDITED")" || true
  tab_read "$RESIDUAL_FIELDS" 2; text="${TAB_FIELDS[0]-}" tracked="${TAB_FIELDS[1]-}"
  RESIDUALS+=("$principal"$'\t'"$right"$'\t'"$resource"$'\t'"$granted"$'\t'"$text"$'\t'"$tracked")
  echo "ALLOWANCE $principal: $right, $text"
}
fence_settle() {
  local entry principal detail id policy residual
  [ "${#CODE_PENDING[@]}" -gt 0 ] || return 0
  [ -n "$FENCE_CREDITED" ] || [ "$FENCE_LIVE_READ" = true ] ||
    no_credit "code: RBAC" "the operator's cluster's fence was not read (live: RBAC)"
  for entry in "${CODE_PENDING[@]}"; do
    IFS="$US" read -r principal detail id policy residual <<<"$entry"
    if [ -n "$FENCE_CREDITED" ]; then
      credit "$principal" "$detail, declared by $id" "cluster:$cluster_name" "$id" "$policy" "$residual"
    else
      declared_finding "$principal" "$detail" "$id"
    fi
  done
  [ -z "$CODE_PASS" ] || [ -z "$FENCE_CREDITED" ] ||
    pass "code: RBAC" "$CODE_PASS, beside ${#CODE_PENDING[@]} grants whose use on the broker's pods its pod fence refuses, declared and live alike"
  CODE_PENDING=() CODE_PASS=""
}
