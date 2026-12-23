# Preserve the exact run script and every top-level measurement or server log on either exit.
SHAPED_OUTPUT=out/infra/infra-7290/shaped/${POD_NAME:?}
preserve_shaped_evidence() {
  local status=$? archive=/work/shaped-evidence.tar.gz answer
  trap - EXIT
  df -B1 /work > /work/disk-final.txt
  printf '%s\n' "$status" > /work/script-exit.txt
  python3 - "$archive" <<'ARCHIVE'
import glob
import os
import sys
import tarfile

suffixes = (".log", ".txt", ".json", ".jsonl", ".calls", ".all", ".live", ".roster", ".out", ".err", ".sh", ".stdout", ".stderr", ".exit", ".toc", ".sql", ".tsv", ".samples", ".lines")
with tarfile.open(sys.argv[1], "w:gz") as archive:
    for path in sorted(glob.glob("/work/*")):
        if os.path.isfile(path) and path.endswith(suffixes):
            archive.add(path, arcname=os.path.basename(path), recursive=False)
ARCHIVE
  if [ "$?" != 0 ]; then
    say "EVIDENCE FAILED archive"
    exit 1
  fi
  answer=$(gcs_curl -X POST -H 'Content-Type: application/octet-stream' -T "$archive" \
    "https://storage.googleapis.com/upload/storage/v1/b/$COPY_BUCKET/o?uploadType=media&name=$(jq -rn --arg s "$SHAPED_OUTPUT/evidence.tar.gz" '$s | @uri')") ||
    { say "EVIDENCE FAILED upload"; exit 1; }
  say "EVIDENCE gs://$COPY_BUCKET/$SHAPED_OUTPUT/evidence.tar.gz generation=$(jq -r .generation <<< "$answer") sha256=$(sha256sum "$archive" | cut -d' ' -f1) bytes=$(stat -c %s "$archive") script_exit=$status"
  exit "$status"
}
trap preserve_shaped_evidence EXIT
