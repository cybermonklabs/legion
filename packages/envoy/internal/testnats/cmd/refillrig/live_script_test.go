package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLiveRoleMarkersJudgesAMissingMarkerBeforeLaterSetup(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"early", "late"} {
		t.Run(phase, func(t *testing.T) {
			script := filepath.Join("..", "..", "..", "..", "scripts", "e2e-refill-live.sh")
			const commands = `
set -euo pipefail
source "$1"
run_dir=$2
missing=$3
fixturebuckets=fixturebuckets
rig=refillrig
listener_port=19030
listener_url=http://listener.example
provisioned=0
live_cluster() {
  cluster_urls=nats://127.0.0.1:14232,nats://127.0.0.1:14233,nats://127.0.0.1:14234
  cluster_monitor_urls=(http://127.0.0.1:14332 http://127.0.0.1:14333 http://127.0.0.1:14334)
}
live_command() {
  case "$1 $2" in
    'fixturebuckets -url')
      [[ "$3" == nats://127.0.0.1:14232 && "$4" == -replicas && "$5" == 3 ]] || return 31
      provisioned=1
      ;;
    'refillrig seed') [[ "$provisioned" == 1 ]] || return 32 ;;
    'refillrig claims')
      shift 2
      local set='' out=''
      while (($#)); do
        case "$1" in
          -set) set=$2; shift 2 ;;
          -out) out=$2; shift 2 ;;
          -release) shift ;;
          *) shift 2 ;;
        esac
      done
      case "$set" in
        early|late)
          if [[ "$set" == "$missing" ]]; then
            printf '[{"marker_error":"proved absent"}]\n' >"$out"
          else
            printf '[]\n' >"$out"
          fi
          ;;
        live) [[ "$missing" == late ]] || return 33; printf '[]\n' >"$out" ;;
        *) return 34 ;;
      esac
      ;;
    *) return 35 ;;
  esac
}
live_listener() { [[ "$provisioned" == 1 && "$5" == 3 ]]; }
live_warm() { :; }
judge() {
  [[ "$1" == role-markers && "$2" == -dir && "$3" == "$run_dir" ]] || return 36
  printf 'FAIL proved absent marker\n'
}
verdict() { printf 'verdict %s %s\n' "$1" "$2"; }
live_role_markers
`
			output, err := exec.CommandContext(t.Context(), "bash", "-c", commands, "refill-live-test", script, t.TempDir(), phase).CombinedOutput()
			if err != nil || strings.TrimSpace(string(output)) != "verdict role-markers FAIL proved absent marker" {
				t.Fatalf("missing %s marker: output=%q error=%v; want the judge's FAIL before later claims or purge waits", phase, output, err)
			}
		})
	}
}

func TestLiveResumeProvisionsThreeReplicasBeforeSeedingOrStartingTheListener(t *testing.T) {
	t.Parallel()
	script := filepath.Join("..", "..", "..", "..", "scripts", "e2e-refill-live.sh")
	const commands = `
set -euo pipefail
source "$1"
run_dir=$2
fixturebuckets=fixturebuckets
rig=refillrig
listener_port=19030
provisioned=0
seed_done=0
live_cluster() {
  cluster_urls=nats://127.0.0.1:14232,nats://127.0.0.1:14233,nats://127.0.0.1:14234
}
live_command() {
  case "$1 $2" in
    'fixturebuckets -url')
      [[ "$3" == nats://127.0.0.1:14232 && "$4" == -replicas && "$5" == 3 ]] || return 31
      provisioned=1
      ;;
    'refillrig seed')
      [[ "$provisioned" == 1 && "$*" == *' -buckets sessions,interests,known -sets base=20000 -create -replicas 3' ]] || return 32
      seed_done=1
      ;;
    'refillrig state') [[ "$seed_done" == 1 ]] || return 33 ;;
    *) return 34 ;;
  esac
}
live_listener() {
  [[ "$provisioned" == 1 && "$seed_done" == 1 && "$5" == 3 ]] || return 35
  printf 'provisioned and seeded before listener\n'
  return 71
}
live_resume
`
	output, err := exec.CommandContext(t.Context(), "bash", "-c", commands, "refill-live-test", script, t.TempDir()).CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 71 || strings.TrimSpace(string(output)) != "provisioned and seeded before listener" {
		t.Fatalf("startup output=%q error=%v, want the arranged stop after three-replica fixture provisioning and seeding", output, err)
	}
}
