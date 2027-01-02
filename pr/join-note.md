#22784 holds `main` at `eeefd052746c` now, with #19752 in it. The head is `@@HEAD@@`. By hand I wrote only this, all in `packages/envoy/natslayout`:

- `native.go`: the role service's live mail is no longer a subject without a store, since #19752 took it from that login. `endedSubjects` no longer names the old role mail, and `endedStores` no longer names `ENVOY_ROLE_MAILBOXES`, which no server has any more.
- `reviewed/native.json`: their twelve crossings of `ROLE` into `MAILBOXES` stand before our first one of `FANOUT`.
- `verify/native_rules_test.go`: `RoleService()` as it is, without the live mail that the test had added.
- Two fault patches fit the joined file again: `nats-native-role-mail-read-unlisted` with their new fault, `nats-native-unknown-subject-is-the-logs` with ours.

The golden file is rendered anew.

Cluster runs of the join `079b0e1722b66e242dc776baffee955e3ac2b97e` with `main` at `eeefd052746c`: `20270102T100558Z-079b0e1722b6-465d` 56 of 56 (the auth service and `cmd/cipherd`), `20270102T100558Z-079b0e1722b6-232f` 66 of 66 (the rest, fault patches, Gazelle, both vets).
