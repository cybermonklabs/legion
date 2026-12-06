package buildjob

import (
	"encoding/json"
	"strings"
)

// startScript runs before setup, using only tools already in the base image. The
// subshell keeps its variables and cleanup trap out of the continuation runner.
// _MODELS_CHECKPOINT_DIR is private to local shell tests; Jobs use the row mount.
func startScript(model, depth, row, commit string) string {
	identity, _ := json.Marshal(struct{ Model, Depth, Row, Commit string }{model, depth, row, commit})
	// JSON escaping protects the record; shell quoting independently protects the script.
	quoted := "'" + strings.ReplaceAll(string(identity[:len(identity)-1]), "'", "'\"'\"'") + "'"
	return `(
checkpoint_dir="${_MODELS_CHECKPOINT_DIR:-` + CheckpointDir + `}"
start_record_tmp=$(mktemp "$checkpoint_dir/.started.json.XXXXXX")
trap 'rm -f -- "$start_record_tmp"' EXIT
start_record_written=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
printf '%s,"Written":"%s"}\n' ` + quoted + ` "$start_record_written" > "$start_record_tmp"
mv -fT -- "$start_record_tmp" "$checkpoint_dir/started.json"
)
`
}
