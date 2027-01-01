# import-daemon-dispatch-skew-pack.sh

Check a pack that [`make-daemon-dispatch-skew-pack.sh`](make-daemon-dispatch-skew-pack.md) made, and fetch its commit into a scratch repository as a shallow commit.
[`make-daemon-dispatch-skew-repo.sh`](make-daemon-dispatch-skew-repo.md) imports the two packs of the Bazel test with it in a build action.

```sh
scripts/e2e/import-daemon-dispatch-skew-pack.sh <scratch-repo> <pack> <commit-id> <tree-id>
```

`<commit-id>` and `<tree-id>` are full 40-digit SHA-1 IDs, and `<tree-id>` is the commit's root tree.
The script first clears each variable that `git rev-parse --local-env-vars` names, such as `GIT_DIR`, `GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES` and `GIT_CONFIG_PARAMETERS`, so an inherited variable can neither send the import to another repository nor lend it objects.
It sets `GIT_NO_LAZY_FETCH` and `GIT_NO_REPLACE_OBJECTS`, and reads no system or global Git configuration.
It refuses a scratch repository that borrows objects through `objects/info/alternates`.

It indexes the pack in a new bare repository inside the scratch repository's Git directory, which it removes at exit, and checks there:

- that the pack holds the commit, and that the commit's root tree is `<tree-id>`;

- that every object reachable from the commit, with the commit as shallow root, is in the pack;

- that the pack holds no other object.

It then fetches the commit from that bare repository into the scratch repository with `--update-shallow`, without tags and without writing `FETCH_HEAD`.
It checks that the scratch repository then holds every object of the commit, and prints `skew pack: verified commit <commit-id> tree <tree-id>`.
A failed check prints `skew pack:` and the reason, and exits 1.

## Regression test

`bash scripts/daemon-dispatch-skew-packs.test.sh` makes a small repository with a parent commit, a tip and a second commit, and runs both pack scripts on it.
Bazel runs it as `//scripts:daemon_dispatch_skew_packs_test`, which is not manual.
It makes a pack of the tip and imports it while an inherited `GIT_DIR` and `GIT_OBJECT_DIRECTORY` name a decoy repository:
the import lands in the named repository, which is then shallow, holds the tip's file and lacks the parent, and the decoy does not get the commit.
It checks that the import rejects:

- a commit that the pack does not hold, the parent;

- a wrong root tree;

- a pack without the commit's blob;

- that pack again, while an inherited `GIT_ALTERNATE_OBJECT_DIRECTORIES` names the source repository, which holds the blob;

- a pack with the parent's history;

- a second pack whose commit needs a blob that only the first import brought, which leaves the scratch repository unchanged.

It also checks that `make-daemon-dispatch-skew-pack.sh` fails when its output path is an existing directory, writes nothing into that directory and leaves no temporary file beside it.
The same test checks the module files of a pack, as [their page](daemon-dispatch-skew-pack-module-files.md#regression-test) describes, and the failure record of an arm, as [its page](daemon-dispatch-skew-go-failures.md) describes.
