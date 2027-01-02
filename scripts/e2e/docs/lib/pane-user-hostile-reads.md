# lib/pane-user-hostile-reads.py

The log, claim and filesystem readers of `pane-user-hostile.sh`.
Python 3, standard library only.
Each subcommand reads one condition of the proof, prints the observed lines or value, and exits 0 where the condition holds and 1 where it does not (2 on an unknown subcommand):

- `claim-on`, `claims-count` and `probe-op`

  the token of a claim on an issue and role from `legion claims list --json`, how many claims that list holds, and the op of a helper record the hostile stub wrote

- `logged-since`, `longest`, `entries`, `fixup`, `boot-named` and `boot-named-nothing-under`

  the lines logged from an offset holding every word, the longest line logged from an offset, the bounded named and counted entries of the workspaces row and of the credential fix-up, the records naming given paths, and the records naming nothing under given directories outside the fix-up's own lines

- `answer-held` and `launch-failure`

  how many bytes of the long answer of the gate's probe a text holds, and the failed-launch records holding that answer in full with the bytes cut named

- `standing`, `standing-without` and `planted`

  the owner, mode, link target and directory names read with no symlink followed, one standing document without a path, and whether the hostile stub's planted entries match the paths asked for and belong to the pane user
