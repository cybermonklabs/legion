# one-machine-setup.sh

- `one-machine-setup.sh`

  on a machine with Docker, the setup of `packages/envoy/deploy/compose/single-node.compose.yml` with the Envoy image of this checkout: an existing setup moves to it in place, and a message that waits is there after the move, after a second `up` and after Docker's restart

```sh
ONE_MACHINE_EVIDENCE_DIR=<dir> bash scripts/e2e/one-machine-setup.sh     # → "one machine setup e2e: PASS in <n>s", exit 0
```

Run it on an amd64 Linux machine that nobody needs, such as a GitHub-hosted `ubuntu-24.04` runner.
It needs Docker with the Compose plugin, Go, systemd and `sudo` without a password.
It restarts Docker, makes a user `clash` with the number 61102 and removes it again, and uses the setup's own project name, ports and volume.
So it refuses a machine that holds the setup already.

The workflow `.github/workflows/setup-proofs.yaml` runs it.
Its `paths` decide which pull requests start it, and `gh workflow run setup-proofs.yaml --ref <branch>` starts it by hand.
It is not a required check, since GitHub starts no run where no path matches.
A change of the listener or of `envoy-infra` alone starts no run: most changes of Envoy are of that kind, and a run takes about eleven minutes, seven of them for the Envoy image.

The driver is `TestTheOneMachineSetup` in `packages/envoy/internal/singlenodetest/setup_test.go`.
Two sessions register at the listener, and one sends to the other.
The driver receives as a session does: it subscribes to the subject on which the listener delivers to the receiver, answers each delivery, and registers the receiver again each time it comes back.
In each case the receiver is away when the message is sent, so the message waits in NATS.
The first case that fails ends the run.

`testdata/limits.compose.yml` beside the driver limits each container: NATS has 1 CPU and 512 MiB, `init`, `buckets` and `stores` 1 CPU and 256 MiB each, and the listener 2 CPUs and 1 GiB.
The evidence directory gets the script's transcript, the image build's log, the driver's output (`driver.log`), the containers' logs (`compose.log`) and how each container stood at the end (`containers.json`).

| case | what it holds |
| :--- | :--- |
| `refused` | beside the setup as it ran before its server had a settings file, `init` refuses the tag `latest` and a user of the machine with the number of `stores`, and NATS runs on |
| `move-in-place` | after the guide's commands for an upgrade, `init` alone and then `up`, NATS reports that it forces each message to disk before it answers, and the message that waited arrives |
| `stores` | `envoy-infra topology check` finds every store that this release declares, each with one copy, with the login that `init` made |
| `second-up` | NATS runs on, `init` keeps that login, and the message that waited arrives |
| `docker-restart` | `systemctl restart docker` alone brings NATS and the listener back, with the settings file, and both the message that waited and a new one arrive |

`move-in-place` starts NATS and `buckets` anew.
The listener runs on, since both setups use the same image, while an operator who also takes a later version of Envoy gets a new listener.
