# old-way-gone.py

`old-way-gone.py` shows that the code of Legion v1, which ran an agent with Legion's plugin under `legion worker-shim`, is gone from the source tree and from the worker image.
It reads one commit with `git` and one image with `crane`, and it changes nothing.

## What it looks for

The script has one row for each part of Legion v1:

- Legion's parts of the plugins for Oh My Pi, Claude Code and Codex.
  `packages/pi-legion` stays for a controller that a person starts.
  Each file and each operation of the tool `legion` in it counts, except those that the script lists in `KEPT_PI_FILES` and `KEPT_OPERATIONS`.
  Its folder `agents/` stays too, because the worker image writes the task agents of each role from it.
  The name of an agent's operation does not count in the two files of `NAMES_OPERATIONS_ONLY`: a test that the controller is refused it, and a count of old records.

- The version checks between the daemon and these plugins.
  The one version number that the daemon still sends, `daemonApiVersion`, does not count.

- The daemon's HTTP API for agents.
  Each route of `packages/daemon/internal/api` counts, except those of the controller, the operator and a health or state read, which the script lists in `KEPT`.
  So a new route for an agent counts too.
  `plans/register`, `tasks/take` and `roots/close` count by name as well, so the control must have them.

- The protocol bridges for Claude Code and Codex.

- The count of messages, the old connection to the agent, and the worker shim.

- The setting `acp_roles`.

Each row has names: files, words in files, files in the image, words in the image's program `legion`, and commands that this program must not know.
A word counts in the whole tree, in all TypeScript and JavaScript of `packages/` and `plugins/`, or in one folder of the daemon, as its row says.
Changelogs, change notes, database migrations, the plans and research under `docs/`, links, and the script with this page do not count.
Each run prints how many files it read, in which folders, and how many it left out for each of these reasons.

## How to run it

`old-way-gone.py --control <commit> --control-image <image> --rev <commit> --image <image> --record <file>` judges the commit `--rev` and the image `--image`.
The control is the parent of the commit that deletes the first part, and the worker image of the last release before it.
Until something is deleted, any commit of main and the image of any release do.
Each run prints from which commit each image was built.
It refuses an image that is not the worker image, because the distribution image has the same program `legion`.
An image is a reference such as `ghcr.io/cybermonklabs/legion-worker:<version>`, or a file that `crane export` wrote.
The image of `--image` must be built from the commit `--rev`, which its program names in `legion version`.
The clone must hold both commits with their files: `git fetch origin <commit>` gets one that is missing.

- PASS, exit 0: the control has every name, and the commit and the image have none.

- FAIL, exit 1: some name is left, and the script prints each with the first three places.

- UNKNOWN, exit 2: the control does not have one of the names, so the search uses a wrong name; or a tree, an image, a route or the list of operations could not be read; or the image is cut off or was built from another commit.
  Without an image the result is always UNKNOWN.

Without `--rev` only the control runs, and EVERY ROW FOUND with exit 0 is its good result.
An empty value, and `--image` without `--rev`, are refused with exit 2.

The table compares the lines of each row, Go and TypeScript without tests, with the estimate of the design.
It also counts the new lines that replaced them.
These are the lines of whole files, so a file that stays for another reason counts as a whole.

The record holds every place that the search found, in both commits and both images.

## Controls

`old-way-gone.py --self-test` needs no image and no network.
It judges a small old tree and a clean one from a repository of its own.
For each name it then judges a clean tree or image with only this name left, which must fail, and a control without this name, which must be UNKNOWN.
