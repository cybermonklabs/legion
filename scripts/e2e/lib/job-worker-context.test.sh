#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)

fail() { printf 'FAIL %s\n' "$*" >&2; exit 1; }

if [ "${1:-}" = --run ]; then
  script=$2 family=$3 scenario=$4 case_root=$5
  namespace=fixture-builds workload_wait=60 pod_wait=60 terminated_wait=60 deadline=60 poll=0
  image=example/worker@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
  tested_revision=fixture-revision
  cache_cpu=1
  run_label_key=fixture-run
  worker_context=''
  capture_dir=''
  capture_auth=''
  capture_aux=()
  work=$case_root/work
  [ -d "$work" ] || fail 'the controller did not create the work slot'
  readonly calls=$case_root/calls
  readonly case_root

  sleep() { fail 'the completed fixture must not poll'; }
  setsid() { fail 'the routing fixture must not start a process session'; }
  kill() { fail 'the routing fixture must not signal a process'; }
  wait() { fail 'the routing fixture must not wait for a process'; }
  mkfifo() { fail 'the routing fixture must not enter watch supervision'; }
  python3() { fail 'the routing fixture must not start the native capture owner'; }
  date() { printf '2026-01-01T00:00:00Z\n'; }
  waited() { "$@"; }
  run_id() { printf 'fixture-run\n'; }
  render_manifest() { printf 'kind: Job\nmetadata:\n  namespace: fixture-builds\n' > "${@: -1}"; }
  cache_cpu_read() { printf '1 1\n'; }
  cache_cpu_holds() { [ "$1 $2" = '1 1' ]; }
  capture_start() {
    capture_dir=$1 capture_auth=$7
    printf '%s\n' "$@" > "$case_root/capture-start"
    shift 8
    capture_aux=()
    local item
    for item in "$@"; do
      case "$item" in image:*) ;; *) capture_aux+=("$item") ;; esac
    done
    mkdir -p "$capture_dir"
  }
  capture_running() { return 0; }
  capture_finish() {
    printf '%s\n' "$@" > "$case_root/capture-finish"
    printf 'fixture-pod\n' > "$capture_dir/pod"
    printf 'fixture-pod-uid\n' > "$capture_dir/uid"
    printf 'Completed\n' > "$capture_dir/terminated"
    printf 'fixture-pod=Succeeded/Completed \n' > "$capture_dir/attempts"
    local c
    if [ "$family" = cache ]; then
      printf 'stage-double=%s\nstage-probe=%s\ndouble=%s\ncache=%s\nfetchers=%s\n' "$image" "$image" "$image" "$image" "$image" > "$capture_dir/images"
    else
      printf 'probe=%s\n' "$image" > "$capture_dir/images"
    fi
    for c in ${capture_aux[@]+"${capture_aux[@]}"} "$capture_auth"; do
      printf 'JOB-RESULT pass\n' > "$capture_dir/$c.log"
      printf '0\n' > "$capture_dir/$c.status"
    done
  }
  reject_client() {
    printf '%s\n' "$*" >> "$case_root/rejected"
    fail "$*"
  }
  jq() {
    local value managed
    [ "$#" = 3 ] && [ "$1" = -r ] && [ "$3" = "$work/created.json" ] || reject_client 'unexpected fixture jq call'
    value=$(cat "$3")
    case "$value" in
      '{"metadata":{"name":"fixture-job","uid":"fixture-uid"},"spec":{"managedBy":"kueue.x-k8s.io/multikueue"}}') managed=kueue.x-k8s.io/multikueue ;;
      '{"metadata":{"name":"fixture-job","uid":"fixture-uid"},"spec":{"managedBy":"kubernetes.io/job-controller"}}') managed=kubernetes.io/job-controller ;;
      *) reject_client 'the admitted Job fixture changed' ;;
    esac
    case "$2" in
      .metadata.name) printf 'fixture-job\n' ;;
      .metadata.uid) printf 'fixture-uid\n' ;;
      '.spec.managedBy // ""') printf '%s\n' "$managed" ;;
      *) reject_client 'unexpected fixture jq expression' ;;
    esac
  }

  kubectl() {
    local current='' selected='' requested_namespace='' verb='' resource='' resource_name=''
    local output='' selector='' container=probe projection=- manifest=''
    local item kind name endpoint account allowed word value all_names='' operation='' managed_by
    local -a files=() args=("$@")
    local -A endpoints=() accounts=() namespaces=()
    IFS=: read -r -a files <<< "${KUBECONFIG-}"
    for item in "${files[@]}"; do
      case "$item" in
        "$case_root/config"|"$case_root/manager"|"$case_root/workers") ;;
        *) reject_client 'the client was asked to read a non-fixture kubeconfig' ;;
      esac
      while IFS=$'\t' read -r kind name endpoint account allowed; do
        case "$kind" in
          current) [ -n "$current" ] || current=$name ;;
          context)
            if [ -z "${endpoints[$name]+set}" ]; then
              all_names+="$name"$'\n'
              endpoints[$name]=$endpoint accounts[$name]=$account namespaces[$name]=$allowed
            fi ;;
          '') ;;
          *) reject_client 'invalid controller-owned kubeconfig row' ;;
        esac
      done < "$item"
    done
    if [ "$#" = 4 ] && [ "$1" = config ] && [ "$2" = get-contexts ] && [ "$3" = -o ] && [ "$4" = name ]; then
      printf 'config-list\t-\t-\t-\tconfig\tget-contexts\t-\tname\t%s\t%s\t%s\t%s\n' \
        "${KUBECONFIG-}" "${HOME-}" "${CLOUDSDK_CONFIG-}" "${GOOGLE_APPLICATION_CREDENTIALS-}" >> "$calls"
      case "$scenario" in
        empty) return 0 ;;
        list-error) return 47 ;;
        partial-list-error) printf 'worker\n'; return 47 ;;
      esac
      printf '%s' "$all_names"
      return 0
    elif [ "$#" = 2 ] && [ "$1" = config ] && [ "$2" = current-context ]; then
      printf 'config-current\t-\t-\t-\tconfig\tcurrent-context\t-\t-\t%s\t%s\t%s\t%s\n' \
        "${KUBECONFIG-}" "${HOME-}" "${CLOUDSDK_CONFIG-}" "${GOOGLE_APPLICATION_CREDENTIALS-}" >> "$calls"
      printf '%s\n' "$current"
      return 0
    fi
    selected=$current
    while [ "$#" -gt 0 ]; do
      word=$1; shift
      case "$word" in
        --context|-n|-o|-l|-c|-f|--sort-by)
          [ "$#" -gt 0 ] || reject_client 'missing kubectl fixture value'
          value=$1; shift
          case "$word" in
            --context) selected=$value ;; -n) requested_namespace=$value ;; -o) output=$value ;;
            -l) selector=$value ;; -c) container=$value ;; -f) manifest=$value ;;
            --sort-by) [ "$value" = .metadata.creationTimestamp ] || reject_client 'unsupported sort order' ;;
          esac ;;
        --context=*) selected=${word#*=} ;;
        --sort-by=.metadata.creationTimestamp|--show-labels|--tail=-1|--watch|--output-watch-events|--for=create|--for=jsonpath=\{.status.clusterName\}|--timeout=60s|--timeout=-1s) ;;
        -*) reject_client "unsupported kubectl fixture option: $word" ;;
        create|get|wait|logs|describe) [ -z "$verb" ] || reject_client 'multiple fixture verbs'; verb=$word ;;
        pod|pods|job|jobs|workloads.kueue.x-k8s.io)
          [ -z "$resource" ] || reject_client 'multiple fixture resources'; resource=$word ;;
        pod/*)
          [ -z "$resource" ] || reject_client 'multiple fixture resources'
          resource=pod; resource_name=${word#pod/} ;;
        *)
          [ -n "$resource" ] && [ -z "$resource_name" ] || reject_client 'unexpected fixture positional argument'
          resource_name=$word ;;
      esac
    done
    endpoint=${endpoints[$selected]:-absent}
    account=${accounts[$selected]:-absent}
    case "$endpoint" in
      https://manager.example.invalid|https://worker-exact.example.invalid|https://worker-suffix.example.invalid) ;;
      *) reject_client 'request selected an unknown fixture endpoint' ;;
    esac
    case "$verb:$resource" in
      create:*) operation=create; projection=$output ;;
      wait:workloads.kueue.x-k8s.io)
        case " ${args[*]} " in *' --for=create '*) operation=workload-create ;; *) operation=workload-placement ;; esac ;;
      get:workloads.kueue.x-k8s.io)
        case "$output" in *'{.metadata.name}'*) operation=workload-detail ;; *) operation=workload-get ;; esac ;;
      get:job)
        case "$output" in *'.status.succeeded'*) operation=job-counts ;; *) operation=job-get ;; esac ;;
      describe:job) operation=job-describe ;;
      wait:pod) operation=pods-wait ;;
      get:pods)
        case " ${args[*]} " in
          *' --watch '*) operation=pods-watch ;;
          *)
            case "$output" in
              *'{.metadata.name}='*) operation=pods-status ;;
              *'{.items[0].metadata.name}'*) operation=pods-first ;;
              *'{.metadata.name}'*) operation=pods-newest ;;
              *) operation=pods-labels ;;
            esac ;;
        esac ;;
      get:pod)
        case "$output" in *imageID*) operation=pod-image ;; *) operation=pod-terminated ;; esac ;;
      logs:pod) operation=log-$container ;;
      *) reject_client "unexpected client call: ${args[*]}" ;;
    esac
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
      "$operation" "$endpoint" "$account" "${requested_namespace:--}" "${resource:--}" "${resource_name:--}" \
      "${selector:--}" "$projection" "${KUBECONFIG-}" "${HOME-}" "${CLOUDSDK_CONFIG-}" "${GOOGLE_APPLICATION_CREDENTIALS-}" >> "$calls"
    [ "$requested_namespace" = fixture-builds ] && [ "${namespaces[$selected]:-}" = fixture-builds ] ||
      reject_client 'request namespace is not authorized'
    case "$operation" in
      create)
        if [ "$family" = leak ]; then
          [ "$manifest" = "$work/job-head.yaml" ] || reject_client 'non-fixture leak manifest'
        else
          [ "$manifest" = "$work/job.yaml" ] || reject_client 'non-fixture manifest'
        fi
        managed_by=kueue.x-k8s.io/multikueue
        [ "$scenario" != direct ] || managed_by=kubernetes.io/job-controller
        if [ "$family" = cache ]; then
          [ "$output" = json ] || reject_client 'cache create must request JSON'
        fi
        case "$output" in
          'jsonpath={.metadata.name} {.metadata.uid}') printf 'fixture-job fixture-uid' ;;
          'jsonpath={.metadata.name} {.metadata.uid} {.spec.managedBy}') printf 'fixture-job fixture-uid %s' "$managed_by" ;;
          json) printf '{"metadata":{"name":"fixture-job","uid":"fixture-uid"},"spec":{"managedBy":"%s"}}\n' "$managed_by" ;;
          *) reject_client 'unsupported create projection' ;;
        esac ;;
      workload-create)
        [ "$selector" = kueue.x-k8s.io/job-uid=fixture-uid ] || return 49
        [ "$scenario" != workload-wait-error ] ;;
      workload-placement|workload-detail|workload-get)
        [ "$selector" = kueue.x-k8s.io/job-uid=fixture-uid ] || return 49
        case "$operation" in
          workload-detail) printf 'fixture-workload\n' ;;
          workload-get)
            if [ "$scenario" = invalid-placement ]; then printf 'worker\nother-worker\n'; else printf 'worker\n'; fi ;;
        esac ;;
      job-get|job-counts|job-describe)
        [ "$resource_name" = fixture-job ] || return 49
        case "$operation" in
          job-get) printf 'Complete:CompletionsReached \n' ;;
          job-counts) printf 'succeeded=1 failed= active= uncounted_s= uncounted_f=\n' ;;
        esac ;;
      pods-watch|pods-wait|pods-labels|pods-status|pods-first|pods-newest)
        [ "$selector" = job-name=fixture-job ] || return 49
        case "$operation" in
          pods-status) printf 'fixture-pod=Succeeded/Completed ' ;;
          pods-first|pods-newest) printf 'fixture-pod\n' ;;
          pods-labels) printf 'fixture-pod fixture-label=value\n' ;;
        esac ;;
      pod-terminated|pod-image|log-*)
        [ "$resource_name" = fixture-pod ] || return 49
        case "$operation" in
          pod-terminated) printf 'Completed\n' ;;
          pod-image)
            if [ "$family" = cache ]; then printf 'cache=%s\n' "$image"; else printf '%s\n' "$image"; fi ;;
          log-*) printf 'fixture endpoint=%s account=%s\nJOB-RESULT pass\n' "$endpoint" "$account" ;;
        esac ;;
    esac
  }

  if [ "$family" = leak ]; then
    definition=$(awk '/^place_arm\(\) \{/{copy=1} copy{print} copy && /^\}/{exit}' "$script")
    [ -n "$definition" ] || fail 'the leak placement consumer is missing'
    eval "$definition"
    definition=$(awk '/^run_arm\(\) \{/{copy=1} copy && /^  mkfifo /{print "}"; stopped=1; exit} copy{print}
      END { if (!stopped) exit 1 }' "$script") || fail 'the leak watch boundary is missing'
    eval "$definition"
    run_arm head "$image"
  else
    definition=$(awk '/^run_label=\$\(run_id\)$/{copy=1} copy{print}' "$script")
    [ -n "$definition" ] || fail 'the routing consumer is missing'
    eval "$definition"
  fi
  exit 0
fi

families='leak pack cache'
case "$*" in
  '') ;;
  '--family leak') families=leak ;;
  '--family pack') families=pack ;;
  '--family cache') families=cache ;;
  *) fail 'usage: bash job-worker-context.test.sh [--family leak|pack|cache]' ;;
esac
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/job-worker-context.XXXXXXXX")
scratch=$(cd -- "$scratch" && pwd -P)
printf 'fixture artifacts: %s\n' "$scratch"
mkdir "$scratch/bin"
for tool in awk cat tail head grep tr wc mkdir dirname; do
  resolved=$(PATH=/usr/bin:/bin type -P "$tool")
  [ -n "$resolved" ] || fail "missing fixture system tool $tool"
  ln -s "$resolved" "$scratch/bin/$tool"
done
failed=0
for family in $families; do
  case "$family" in
    leak) script=$lib/../leak-guard-image-job.sh ;;
    pack) script=$lib/../pack-memory-job.sh ;;
    cache) script=$lib/../repository-cache-burst-job.sh ;;
  esac
  for scenario in exact-first suffix-first suffix-only no-match empty ambiguous list-error partial-list-error current-worker workload-wait-error invalid-placement direct; do
    for selection in file manager-first-list worker-first-list; do
      case_root=$scratch/$family-$scenario-$selection
      mkdir "$case_root" "$case_root/work"
      printf 'current\tmanager\ncontext\tmanager\thttps://manager.example.invalid\tmanager-account\tfixture-builds\n' > "$case_root/manager"
      exact=$'context\tworker\thttps://worker-exact.example.invalid\texact-account\tfixture-builds\n'
      suffix=$'context\tgke_example_zone_worker\thttps://worker-suffix.example.invalid\tsuffix-account\tfixture-builds\n'
      case "$scenario" in
        exact-first) printf '%s%s' "$exact" "$suffix" ;;
        suffix-first) printf '%s%s' "$suffix" "$exact" ;;
        suffix-only) printf '%s' "$suffix" ;;
        no-match) printf 'context\tother\thttps://worker-exact.example.invalid\tother-account\tfixture-builds\n' ;;
        current-worker) printf 'context\tworker\thttps://manager.example.invalid\tmanager-account\tfixture-builds\n' ;;
        empty|list-error) : ;;
        ambiguous) printf '%scontext\tgke_other_zone_worker\thttps://worker-suffix.example.invalid\tother-account\tfixture-builds\n' "$suffix" ;;
        *) printf '%s' "$exact" ;;
      esac > "$case_root/workers"
      if [ "$scenario" = current-worker ]; then
        printf 'current\tworker\n' > "$case_root/manager"
        printf 'context\tmanager\thttps://manager.example.invalid\tmanager-account\tfixture-builds\n' >> "$case_root/manager"
        printf 'context\tworker\thttps://manager.example.invalid\tmanager-account\tfixture-builds\n' >> "$case_root/manager"
      fi
      cat "$case_root/manager" "$case_root/workers" > "$case_root/config"
      case "$selection" in
        file) kubeconfig=$case_root/config ;;
        manager-first-list) kubeconfig=$case_root/manager:$case_root/workers ;;
        worker-first-list) kubeconfig=$case_root/workers:$case_root/manager ;;
      esac
      printf 'fixture-auth-config\n' > "$case_root/cloud-config"
      printf 'fixture-application-config\n' > "$case_root/application-config"
      for file in config manager workers cloud-config application-config; do
        cp "$case_root/$file" "$case_root/$file.before"
      done
      status=0
      env -i PATH="$scratch/bin" HOME="$case_root" TMPDIR="$case_root" \
        KUBECONFIG="$kubeconfig" CLOUDSDK_CONFIG="$case_root/cloud-config" \
        GOOGLE_APPLICATION_CREDENTIALS="$case_root/application-config" \
        /bin/bash --noprofile --norc "$lib/job-worker-context.test.sh" --run "$script" "$family" "$scenario" "$case_root" \
        > "$case_root/output" 2>&1 || status=$?
      want_status=0
      endpoint=https://worker-exact.example.invalid account=exact-account
      placement=1 pods=1
      case "$scenario" in
        suffix-only) endpoint=https://worker-suffix.example.invalid account=suffix-account ;;
        no-match|empty|list-error|partial-list-error)
          if [ "$family" = leak ]; then pods=0
          else endpoint=https://manager.example.invalid account=manager-account; fi
          case "$scenario" in empty|list-error|partial-list-error) [ "$family" = leak ] || placement=0 ;; esac ;;
        ambiguous|current-worker|workload-wait-error|invalid-placement)
          pods=0; [ "$family" = leak ] || want_status=2 ;;
        direct) placement=0 endpoint=https://manager.example.invalid account=manager-account ;;
      esac
      operations=create
      if [ "$family" != leak ] && [ "$scenario" != direct ]; then operations+=' config-list'; fi
      if [ "$placement" = 1 ]; then
        operations+=' workload-create'
        if [ "$scenario" != workload-wait-error ]; then
          [ "$family" != leak ] || operations+=' workload-detail'
          operations+=' workload-placement workload-get'
          if [ "$scenario" != invalid-placement ]; then
            [ "$family" != leak ] || operations+=' config-list'
            case "$scenario" in
              exact-first|suffix-first|suffix-only|current-worker) operations+=' config-current' ;;
            esac
          fi
        fi
      fi
      routed_capture=0
      if [ "$pods" = 1 ]; then
        case "$scenario" in exact-first|suffix-first|suffix-only) [ "$family" = leak ] || routed_capture=1 ;; esac
        case "$family:$routed_capture" in
          leak:*) operations+=' pods-wait pods-first pods-labels' ;;
          pack:1) operations+=' workload-detail pods-wait pods-labels job-get pods-status job-counts' ;;
          pack:0) operations+=' pods-wait pods-labels job-get pods-status pods-newest pod-terminated pod-image log-probe pods-status' ;;
          cache:1) operations+=' workload-detail pods-wait pods-labels job-get pods-status job-counts' ;;
          cache:0) operations+=' pods-wait pods-labels job-get pods-status pods-newest pod-terminated pod-image log-double log-fetchers log-cache pods-status' ;;
        esac
      fi
      expected=$case_root/expected
      : > "$expected"
      for operation in $operations; do
        target=https://manager.example.invalid identity=manager-account ns=fixture-builds
        resource=- resource_name=- selector=- projection=-
        case "$operation" in
          create)
            projection='jsonpath={.metadata.name} {.metadata.uid} {.spec.managedBy}'
            [ "$family" != cache ] || projection=json ;;
          config-list) target=- identity=- ns=- resource=config resource_name=get-contexts projection=name ;;
          config-current) target=- identity=- ns=- resource=config resource_name=current-context ;;
          workload-*) resource=workloads.kueue.x-k8s.io selector=kueue.x-k8s.io/job-uid=fixture-uid ;;
          job-*) resource=job resource_name=fixture-job ;;
          pods-*)
            target=$endpoint identity=$account resource=pods selector=job-name=fixture-job
            [ "$operation" != pods-wait ] || resource=pod ;;
          pod-*|log-*) target=$endpoint identity=$account resource=pod resource_name=fixture-pod ;;
        esac
        printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
          "$operation" "$target" "$identity" "$ns" "$resource" "$resource_name" "$selector" "$projection" \
          "$kubeconfig" "$case_root" "$case_root/cloud-config" "$case_root/application-config" >> "$expected"
      done
      arguments_ok=1
      if [ "$routed_capture" = 1 ] && [ "$pods" = 1 ]; then
        want_context=worker
        [ "$scenario" != suffix-only ] || want_context=gke_example_zone_worker
        {
          printf '%s\n' "$case_root/work/capture" "$want_context" fixture-builds fixture-job 0 60
          if [ "$family" = pack ]; then
            printf '%s\n' probe fixture-workload
          else
            printf '%s\n' cache fixture-workload double fetchers image:stage-double image:stage-probe image:double image:cache image:fetchers
          fi
        } > "$case_root/expected-start"
        printf '%s\n' 'Complete:CompletionsReached ' 'succeeded=1 failed= active= uncounted_s= uncounted_f=' > "$case_root/expected-finish"
        cmp -s "$case_root/expected-start" "$case_root/capture-start" || arguments_ok=0
        cmp -s "$case_root/expected-finish" "$case_root/capture-finish" || arguments_ok=0
      elif [ -e "$case_root/capture-start" ] || [ -e "$case_root/capture-finish" ]; then
        arguments_ok=0
      fi
      if [ "$arguments_ok" != 1 ] || [ "$status" != "$want_status" ] || [ -e "$case_root/rejected" ] || ! cmp -s "$expected" "$case_root/calls"; then
        printf 'FAIL %s %s %s: exit %s, expected %s\n' "$family" "$scenario" "$selection" "$status" "$want_status" >&2
        printf 'expected requests:\n' >&2; cat "$expected" >&2
        printf 'observed requests:\n' >&2; cat "$case_root/calls" >&2
        [ ! -e "$case_root/rejected" ] || cat "$case_root/rejected" >&2
        cat "$case_root/output" >&2
        failed=1
      else
        printf 'PASS %s %s %s\n' "$family" "$scenario" "$selection"
      fi
      for file in config manager workers cloud-config application-config; do
        cmp -s "$case_root/$file" "$case_root/$file.before" || fail "caller $file changed"
      done
    done
  done
done
exit "$failed"
