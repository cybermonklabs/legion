# lib/daemon-rig.sh

`daemon_rig_plugin ROOT HOME_DIR OMP_PATH TOKEN_PATH PROJECT` prepares the plugin-gate stand-in and operator token for a real daemon process proof that launches no agents.
It reads the plugin manifests and daemon contract from `ROOT`, so a proof that builds two revisions can prepare a separate home for each revision.
The caller selects `HOME` and `LEGION_OMP_PATH` when it starts the daemon.
