# guest-power-loss.sh

- `guest-power-loss.sh`

  boots a pinned Debian kernel under QEMU and, inside it, cuts the power under the Claude Code bridge's delivery journal and under the Claude Code plugin's save of a handed turn record.
  It checks that every record the journal answered durable is still there after the loss, that the bridge answered nothing before the record that decides it was durable, that a Send the bridge answered taken still has its row in Claude Code's transcript after the loss, that a journal whose pod's disk is gone comes back whole from its store, its take included, also where a local file older than the store's row is found beside it, and that a turn record the plugin's save answered handed is still handed after the loss.
  Manual: the daemon's own test binary in the guest, the fake Claude Code of the bridge's tests, the plugin's turn state compiled with the pinned Bun, a PostgreSQL server for one case, and no daemon, no Envoy and no real Claude Code.

Run from the checkout on Linux x86-64 with go, curl, sha256sum, dpkg-deb, dpkg-query, ldd, xz, gzip, getent, timeout and a writable, absolute `TMPDIR`.
It needs no privilege and no `/dev/kvm`: QEMU emulates the guest (TCG), so it runs as an ordinary user in a container, under gVisor too.
The launcher-restore case also needs `LEGION_TEST_PG_DSN` to name a PostgreSQL server over TCP, as `postgres://<user>:<password>@<host>[:<port>]/<database>`, whose user may create and drop databases.
The handed-save case also needs python3 with PyYAML, tar, HTTPS to `registry.npmjs.org`, and the checkout's `node_modules` (`bun install --frozen-lockfile`).

```bash
bash scripts/e2e/guest-power-loss.sh
bash scripts/e2e/guest-power-loss.sh --cases create-or-replace
```

`--cases` takes a comma-separated list and defaults to all five.
In a container of 6 CPUs the emulated guest ran all five cases in 56 s, and the handed-save case alone in 42 s.

## What it fetches

`scripts/e2e/guest-power-loss.pins` names 100 Debian 13 (trixie) packages, each with its version, its path and its SHA-256, as the Packages index of `https://snapshot.debian.org/archive/debian/20261201T000000Z/` gives them: QEMU and its firmware, the cloud kernel `linux-image-6.12.117+deb13-cloud-amd64`, `busybox-static`, `dmsetup`, `e2fsprogs`, `cpio`, and the libraries they load.
The script fetches each package the image has not installed from that snapshot, refuses one whose SHA-256 differs, and unpacks it in its work directory.
It uses a package the image has installed as it is, and its log names that package's version beside the pin.
For the handed-save case it also fetches the Bun that `.bun-version` pins, the `bun-linux-x64` row of `.github/ci-tools.yaml`, from npm with `.github/scripts/ci-tools.sh`, which refuses a binary whose SHA-256 is not the row's, and the script refuses a binary whose version is not `.bun-version`'s.

## The guest

The script builds the daemon's `internal/claudebridge` test binary from the checkout and puts it in a busybox initramfs with the kernel's `virtio_blk`, `dm-mod`, `dm-flakey` and network modules, `dmsetup` and `e2fsck`.
It also copies the package's `testdata` there, and the guest runs the test binary in that copy, as `go test` runs one in its package's directory: the bridge's fake Claude Code reads its fixtures from there.
For the handed-save case it compiles `scripts/e2e/guest-power-loss/handed-save.ts` with the fetched Bun (`bun build --compile`), which puts that Bun in the binary it writes, and copies the binary and the glibc libraries it loads into the initramfs; its log names the binary's SHA-256 and its Bun's revision.
The guest's disk is a 1 GiB image holding ext4 with no journal, under a dm-flakey device.
The guest turns periodic writeback off, so only an fsync puts a write on the device before the cut.
With no journal, a rename reaches the device only through its directory's fsync, never with a later fsync of another file, so the loss shows a missing directory fsync.

A power loss is three steps.
The guest loads a dm-flakey table that drops every write, unmounts the file system, so that its page cache goes nowhere, and loads the normal table again.
Then `e2fsck -fy` checks the file system, as a machine checks one with no journal at boot after a crash, and the guest mounts it again.
What the remount reads is only what an fsync put on the device before the cut.

## The named test

`TestTheDeliveryJournalSurvivesLossOfUnsyncedWritesAndLauncherRestore`, in `packages/daemon/internal/claudebridge/guestpowerloss_test.go`, is the named test `the delivery journal survives loss of unsynced writes and launcher restore`.
It skips unless `LEGION_GUEST_POWER_LOSS` names a case and a phase, which only this script sets.
For each case the guest runs the test twice.
The write phase drives the journal to the case's cut, writes what it saw to the guest's memory, which the loss does not touch, and prints a ready line.
The guest then kills it and its fake Claude Code with SIGKILL, cuts the power, and runs the check phase, a new process, against what is left.

- Case `take-boundary` runs the real bridge (`Run`) over the fake Claude Code its tests use, and sends one marked frame through its inbox.
  It frees the journal's syncs up to the handover's and holds the take's: the take's record is written and not durable, the point where the bridge holds its answer back until that record is durable.
  After the loss the journal must hold the capture's start and the frame's handover with the exact line the bridge wrote to Claude Code, and, where the inbox client read an answer before the cut, the take too.

- Case `answer-observed` runs the same bridge and is cut once the inbox client has read the take answer and the Send's settled line, and the bridge has forwarded the turn's tool start.
  The fake Claude Code writes the frame's row to its transcript, with no fsync of its own, before it echoes the frame.
  The transcript is `projects/project/<session>.jsonl` under the rig's `CLAUDE_CONFIG_DIR`, the directory that also holds the journal's `legion-bridge/`, under the case's `TMPDIR` on the dm-flakey device.
  The write phase holds every fsync the bridge makes of the transcript (`syncTranscript`) while the inbox client waits 10 s for the answer.
  An answer then may only be `take_unrecorded`, which claims no saved row, and the receipts connection must carry no line for 2 s; the write phase then frees the syncs and waits for the settled line, which the bridge sends once a sync covers the row.
  A bridge that answers taken, or sends the settled line, while the syncs are held fails the write phase; one that holds its answer must answer taken once the syncs are freed.
  After the loss the journal must hold the handover with its exact line, the take, and the output record of the tool, in that order, and the transcript must hold the Send's row.

- Case `create-or-replace` opens a journal in a new directory, appends ten frames, closes it, opens it again, which replaces the file with a rewrite, and appends ten more, and is cut there.
  After the loss the journal must hold all twenty frames.

- Case `launcher-restore` opens a journal whose store is a new database on the `LEGION_TEST_PG_DSN` server, as the bridge opens its store from its environment, and appends twenty frames and then a take of the last.
  Once ten frames are durable, the write phase copies the journal's file into the guest's memory, which the loss does not touch: a local file older than the store's row.
  After the loss the guest deletes the journal's directory, as a new pod starts with nothing of the old one's disk.
  The check phase restores the journal's row from the store into that directory, as the launcher does before the bridge starts (`claudeKeeper` in `packages/daemon/internal/launcher/claude.go`), opens the journal on its store, and must find all twenty frames and the take.
  It then puts the older copy back as the local file, as a bridge finds a disk that came back older than its row, opens the journal on its store again, and must find the same: the journal joins its file with the row by seq.
  It then drops the database.
  The guest reaches the server only through QEMU's user network with `restrict=on` and one forward, of `10.0.2.100:5432`, which starts busybox `nc` to the server for each connection.

Real Claude Code is not needed for any case.
What the bridge's cases check is the bridge's own durability: which records the journal fsyncs, which transcript rows the bridge fsyncs, and in what order against its answers and its forwarded output.
The fake Claude Code gives the bridge the same lines a real one does for that (the frame read, its transcript row, its echo, a tool use, a result).

## The plugin's handed save

Case `handed-save` runs `scripts/e2e/guest-power-loss/handed-save.ts`, compiled as above, in place of the test binary, with the same two phases, ready line, kill and loss.
Its write phase makes a turn file's directories and writes the file with one `reserved` record, each fsynced by the driver's own calls, as a session's state directory and record are durable long before it hands a Send over.
It then runs the plugin's own save of that record moved to `handed`: `handOver` of the turn state in `packages/claude-envoy/src/user-turn-state.ts`, which saves the file with `writeDurableStateFile` in `packages/claude-envoy/src/session-state.ts`.
It reads the file back before it prints its ready line, so a save that left the record anything but `handed` fails the write phase rather than the loss.
The check phase reads the file with the plugin's own reader, `readUserTurnState`, and passes only where it holds the record `handed`.
What the case checks is the save's own calls under the pinned Bun: that the fsync of the new file, its rename over the old one and the fsync of their directory each reach the device before the save resolves.

## Evidence and exit

The script prints its work directory and keeps it.
`guest.log` there is the guest's console: each phase's output, prefixed with the guest's case and phase, `e2fsck`'s report of each loss, and one `GUEST-RESULT` line for each case.
The script then prints one `PASS` or `FAIL` line for each case.
Exit 0 means every case passed, 1 means a case failed, and 2 means a prerequisite was refused.

## Negative controls

Each control is the same command at a head with one change.

- Answer before the take is durable: `answerTaken`, in `packages/daemon/internal/claudebridge/evidence.go`, answers the delivery before it records the take.
  `take-boundary` fails: the inbox client reads the answer while the take's sync is held, and the take is gone after the loss.

- Answer a take before a sync covers its row: `answerSynced`, in `packages/daemon/internal/claudebridge/receipts.go`, answers every take at once.
  `answer-observed` fails in its write phase: the inbox client reads the answer taken while the transcript's syncs are held.

- No fsync of an append: `Append`, in `packages/daemon/internal/claudebridge/journal.go`, writes its batch without `j.file.Sync()`.
  `answer-observed` fails, since every record after the open is gone, and `create-or-replace` loses the ten frames of its second open.
  `take-boundary` fails after its 300 s bound, since its write phase waits for a sync to hold that no append makes.
  `launcher-restore` passes, since its store holds each batch.

- No directory fsync: `syncJournalDir`, in the same file, returns nil without syncing.
  `create-or-replace` fails: the rename of the second open's rewrite never reached the device, so the directory still names the first open's file, which that rename deleted; `e2fsck` clears the name, and none of the twenty frames is left.

- No store append: `Append` skips `j.sink.Append`.
  `launcher-restore` fails, since the restored row holds none of the twenty frames.
  This is the control for a journal that answers durable on its pod-local file alone.
  The case runs no keeper, and the launcher's keeper never saves the journal, so a head that leaves the journal's store to the keeper's periodic copy leaves the row here as empty as this change does.

- Prefer the local file over the store row: `restore`, in the same file, returns the local file's records whenever the file holds any.
  `launcher-restore` fails at its second open: the journal beside the older local file holds ten of the twenty frames and no take.

- Drop the take at a rebuild: `restore` returns every record but the take records.
  `launcher-restore` fails at its first open: the journal restored from the store holds the twenty frames and no take.

- Commit the store's writes asynchronously: `OpenWrite16` and `OpenWrite17`, in `packages/daemon/internal/ompsessions/open.go`, set `synchronous_commit = off`.
  No case here can fail under it: such a commit loses a write only where the PostgreSQL server crashes before the write's WAL is flushed, the guest's power loss never reaches that server, and a Postgres crash cannot make that loss happen every time.
  `TestTheOpeningsSetEachEntryTheListMarksAndNoOther`, in `packages/daemon/internal/ompsessions/leftsettings_test.go`, fails under it instead, since each write opening must set `synchronous_commit` as `LeftSettings` lists it.

`handed-save` runs none of the daemon's code, so no change above reaches it.

- No fsync in the plugin's save: `writeDurableStateFile`, in `packages/claude-envoy/src/session-state.ts`, writes and renames as `writeAtomicStateFile` does, with no fsync.
  `handed-save` fails after the loss, not in its write phase: the turn file holds the record `reserved`.

- No directory fsync in the plugin's save: `writeDurableStateFile` skips the fsync of the file's directory after the rename.
  `handed-save` fails after the loss, not in its write phase: the rename never reached the device, so the directory still names the reserved file.
