# shellcheck shell=bash
# Sourced by the issue-create proofs to copy a credential-checked log to stdout.
print_log() {
  # An earlier bun command on the same pipe leaves O_NONBLOCK set on fd 1/2,
  # which makes cat fail with EAGAIN once a log fills the 64 KiB pipe buffer.
  python3 -c 'import os, shutil, sys
os.set_blocking(1, True)
os.set_blocking(2, True)
with open(sys.argv[1], "rb") as src:
  shutil.copyfileobj(src, sys.stdout.buffer)
sys.stdout.buffer.flush()' "$1"
}
