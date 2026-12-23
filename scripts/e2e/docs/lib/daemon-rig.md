# lib/daemon-rig.sh

`daemon_rig_plugin ROOT HOME_DIR OMP_PATH TOKEN_PATH PROJECT CONTRACT` prepares the plugin-gate stand-in and operator token for a real daemon process proof that launches no agents.
It reads the plugin manifests from `ROOT`. The caller passes the daemon contract for the binary it boots, so the rig can run without the checkout's contract script.
The caller selects `HOME` and `LEGION_OMP_PATH` when it starts the daemon.
