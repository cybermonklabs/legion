import json
from pathlib import Path
import runpy
import unittest


class BrokerInputsTest(unittest.TestCase):
    def test_guard_covers_runfile_owners_and_rule_packages(self):
        directory = Path(__file__).absolute().parent
        owners = json.loads((directory / 'broker_role_runfiles.packages.json').read_bytes())
        rules = {'', 'bazel/bun', 'bazel/go', 'bazel/nats', 'bazel/patches', 'bazel/postgres', 'bazel/sh',
                 'bazel/tools', 'plugins/pi-dispatch'}
        selector = runpy.run_path(str(directory.parent / '.github/scripts/ci-required.py'))
        self.assertEqual([], sorted((set(owners) | rules) - selector['BROKER_DECLARATION_PACKAGES']))

    def test_manifest_names_backing_files_for_both_kinds_of_link_in_both_providers(self):
        manifest = Path(__file__).absolute().with_name('broker_link_runfiles.json')
        self.assertEqual([
            'scripts/broker-runfiles.bzl',
            'scripts/broker_role_inputs_test.py',
            'scripts/e2e/dispatch-broker-clients.ts',
            'scripts/e2e/dispatch-broker.sh',
        ], json.loads(manifest.read_bytes()))

    def test_broker_runfiles_are_covered_by_the_selector(self):
        directory = Path(__file__).absolute().parent
        manifest = directory / 'broker_role_runfiles.json'
        files = set(json.loads(manifest.read_bytes()))
        self.assertIn('bazel/sh/deadline.sh', files)
        self.assertIn('scripts/e2e/dispatch-broker.sh', files)
        self.assertIn('scripts/e2e/lib/go-tests-passed.sh', files)
        generated = {
            'bazel/nats/nats_server', 'bazel/nats/server_jetstream', 'bazel/nats/server_jetstream.service_specs.json',
            'bazel/postgres/dispatch_snapshot.tar.zst', 'bazel/postgres/pg_ready', 'bazel/postgres/pg_server',
            'bazel/postgres/pg_server_in_memory', 'bazel/postgres/server_dispatch',
            'bazel/postgres/server_dispatch.service_specs.json',
            'packages/daemon/internal/daemon/rig_binary_/rig_binary',
            'packages/dispatch-client/dispatch_cli_bundle', 'packages/envoy/cmd/dispatch/dispatch_test_plain_/dispatch',
            'packages/envoy/internal/testnats/cmd/fixturebuckets/fixturebuckets_test_plain_/fixturebuckets',
            'scripts/dispatch_broker_clients_bundle', 'scripts/dispatch_broker_role_test',
            'scripts/dispatch_broker_role_test_run', 'scripts/dispatch_broker_role_test_service',
            'scripts/dispatch_broker_role_test_service.env.json',
            'scripts/dispatch_broker_role_test_service.service_specs.json',
        }
        selected = runpy.run_path(str(directory.parent / '.github/scripts/ci-required.py'))['is_broker_input']
        self.assertEqual([], sorted(path for path in files - generated if not selected(path)))
