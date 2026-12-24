# lib/nats-image.sh

Sets `nats_image` to `testnats.HubImage`, the digest-pinned nats-hub image of the nats-server fork's cut that `packages/envoy/go.mod` replaces nats-server with, which the clustered hub and live proofs use.
The listener and the Legion daemon refuse a nats-server below the floor `packages/envoy/natsversion` holds, every 2.10 among them, so a proof on any older image never brings its stack up; reading the Go tests' own constant keeps the two from drifting.
Needs `$root`; ends the script when it cannot read the constant, and says so on stderr under `set -e` too.
`claude-backend-tmux.sh`, the operator walkthrough's `record-casts.sh` and pi-legion's skill-scenario rig source it.
