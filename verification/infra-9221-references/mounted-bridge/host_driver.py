import dataclasses
import hashlib
import json
import os
import re
import shlex
import subprocess
import time
from pathlib import Path
from queue import Queue
from threading import Thread

from backlink_fixture import TOKEN


@dataclasses.dataclass
class Run:
    stdout: str
    stderr: str
    code: int
    seconds: float
    command: list[str]
    cwd: str
    artifacts: dict
    mcp_is_error: bool | None = None


class Host:
    def __init__(self, name, plugin, scratch, bun):
        self.name = name
        self.plugin = Path(plugin).absolute()
        self.cli = self.plugin / 'bin/dispatch'
        self.artifacts = {}
        self.identify(self.plugin / 'dist/dispatch.js')
        self.scratch = scratch
        self.scratch.mkdir(mode=0o700)
        self.bun = Path(bun).absolute()
        for path in ('home', 'state', 'runtime', 'codex-home', 'claude-home', 'plugin-data', 'tmp'):
            (self.scratch / path).mkdir(mode=0o700)
        self.config = (self.scratch / 'claude-home' if name == 'claude' else self.scratch) / 'envoy.json'
        path = f'{self.bun.parent}:/usr/bin:/bin'
        self.env = {
            'PATH': path, 'HOME': str(self.scratch / 'home'), 'XDG_CONFIG_HOME': str(self.scratch / 'home'),
            'XDG_RUNTIME_DIR': str(self.scratch / 'runtime'), 'TMPDIR': str(self.scratch / 'tmp'),
            'DISPATCH_STATE_DIR': str(self.scratch / 'state'), 'BUN_RUNTIME_TRANSPILER_CACHE_PATH': '0',
            'ENVOY_CONFIG_FILE': str(self.config), 'PLUGIN_DATA': str(self.scratch / 'plugin-data'),
            'LC_ALL': 'C.UTF-8',
        }
        self.proc = None
        self.rpc_id = 0
        self.inbox = Queue()

    def identify(self, path):
        self.artifacts[str(path)] = hashlib.sha256(path.read_bytes()).hexdigest()

    def connect(self, url, bad_token=False, *, token=TOKEN):
        token = 'synthetic-denied-token' if bad_token else token
        self.config.write_text(json.dumps({'envoy': {'enabled': False}, 'dispatch': {
            'enabled': True, 'serverUrl': url, 'token': token}}))
        self.config.chmod(0o600)
        if self.name == 'omp':
            manifest = json.loads((self.plugin / 'package.json').read_text())
            matches = [self.plugin / directory / 'dispatch' for directory in manifest['omp']['bin']
                       if (self.plugin / directory / 'dispatch').is_file()]
            assert matches == [self.cli], 'Oh My Pi manifest does not expose the tested dispatch entry'
            self.env.update(DISPATCH_HOST='omp', DISPATCH_SESSION_ID='synthetic-omp')
        elif self.name == 'claude':
            self.env.update(CLAUDE_CODE_SESSION_ID='synthetic-claude',
                            CLAUDE_CONFIG_DIR=str(self.scratch / 'claude-home'),
                            CLAUDE_PLUGIN_ROOT=str(self.plugin),
                            CLAUDE_ENV_FILE=str(self.scratch / 'session-start.sh'))
            hooks = json.loads((self.plugin / 'hooks/hooks.json').read_text())
            hook = hooks['hooks']['SessionStart'][0]['hooks'][0]
            command = [hook['command'], *[part.replace('${CLAUDE_PLUGIN_ROOT}', str(self.plugin)) for part in hook['args']]]
            assert command[-1] == 'open-asks'
            self.identify(Path(command[1]))
            run = subprocess.run(command, cwd=self.scratch, env=self.env, capture_output=True, text=True,
                                 input=json.dumps({'session_id': 'synthetic-claude', 'cwd': str(self.scratch)}), timeout=20)
            (self.scratch / 'start-hook.json').write_text(json.dumps({'command': command, 'exit': run.returncode,
                'stdout': run.stdout, 'stderr': run.stderr}, indent=2))
            assert run.returncode == 0, run.stderr + run.stdout
            assert 'DISPATCH_HOST=claude' in Path(self.env['CLAUDE_ENV_FILE']).read_text()
        elif self.name == 'codex':
            self.env.update(CODEX_HOME=str(self.scratch / 'codex-home'))
            manifest = json.loads((self.plugin / '.codex-plugin/plugin.json').read_text())
            server = manifest['mcpServers']['envoy']
            assert server['command'] == 'bun'
            self.server_command = [str(self.bun), '--no-env-file', '--config=/dev/null', *server['args']]
            self.server_cwd = (self.plugin / server['cwd']).resolve()
            self.identify((self.server_cwd / server['args'][0]).resolve())
            self.stderr_file = (self.scratch / 'codex-server.stderr').open('w')
            self.proc = subprocess.Popen(self.server_command, cwd=self.server_cwd, env=self.env,
                                         stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=self.stderr_file,
                                         text=True, encoding='utf-8', bufsize=1)
            self.reader = Thread(target=self.read_responses, daemon=True)
            self.reader.start()
            self.rpc('initialize', {'protocolVersion': '2024-11-05', 'capabilities': {},
                                    'clientInfo': {'name': 'backlink-acceptance', 'version': '1'}})
            self.send('notifications/initialized', {})
            tool = self.rpc('tools/list', {})['tools']
            assert any(row['name'] == 'dispatch' for row in tool), 'installed package did not expose the intended MCP tool'
            no_thread = self.rpc('tools/call', {'name': 'dispatch', 'arguments': {'args': ['--help']}})
            assert no_thread.get('isError') is True and 'thread' in no_thread['content'][0]['text']
            (self.scratch / 'codex-no-thread.json').write_text(json.dumps(no_thread, indent=2))

    def read_responses(self):
        try:
            for line in self.proc.stdout:
                self.inbox.put(json.loads(line))
        except (OSError, ValueError) as error:
            self.inbox.put(error)
        finally:
            self.inbox.put(None)

    def send(self, method, params, rpc_id=None):
        message = {'jsonrpc': '2.0', 'method': method, 'params': params}
        if rpc_id is not None:
            message['id'] = rpc_id
        self.proc.stdin.write(json.dumps(message) + '\n')
        self.proc.stdin.flush()

    def rpc(self, method, params):
        self.rpc_id += 1
        request_id = self.rpc_id
        self.send(method, params, request_id)
        deadline = time.monotonic() + 18
        while time.monotonic() < deadline:
            message = self.inbox.get(timeout=max(0, deadline - time.monotonic()))
            if message is None or isinstance(message, Exception):
                raise RuntimeError(f'Codex stream closed, see {self.scratch}/codex-server.stderr')
            if message.get('id') == request_id:
                if 'error' in message:
                    raise RuntimeError(str(message['error']))
                return message['result']
        raise TimeoutError('Codex MCP response deadline')

    def command(self, options):
        start = time.monotonic()
        if self.name == 'codex':
            args = {'name': 'dispatch', 'arguments': {'args': options}, '_meta': {'threadId': 'synthetic-thread'}}
            raw = self.rpc('tools/call', args)
            text = ''.join(row['text'] for row in raw['content'] if row['type'] == 'text')
            ending = re.search(r'\[exit (\d+)\]\s*$', text)
            assert ending is not None, f'MCP result missing CLI exit framing: {text[:200]}'
            assert ending[1] != '0' or raw.get('isError', False) is False
            return Run(text[:ending.start()], '', int(ending[1]), round(time.monotonic() - start, 4),
                       [*self.server_command, 'tools/call', json.dumps(args, sort_keys=True)],
                       str(self.server_cwd), self.artifacts, raw.get('isError', False))
        self.identify(self.cli)
        command = [str(self.cli), *options]
        if self.name == 'claude':
            command = ['/bin/bash', '--noprofile', '--norc', '-c',
                       '. "$CLAUDE_ENV_FILE" && exec ' + shlex.join(command)]
        proc = subprocess.run(command, cwd=self.scratch, env=self.env, capture_output=True, text=True, timeout=18)
        return Run(proc.stdout, proc.stderr, proc.returncode, round(time.monotonic() - start, 4),
                   command, str(self.scratch), self.artifacts)

    def close(self):
        if self.proc is None:
            return
        self.proc.stdin.close()
        try:
            self.proc.wait(timeout=2)
        except subprocess.TimeoutExpired:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=2)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait(timeout=2)
        self.reader.join(timeout=2)
        self.stderr_file.close()
