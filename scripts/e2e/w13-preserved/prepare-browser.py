from hashlib import sha256
from pathlib import Path
import re
import sys

folder = Path(__file__).resolve().parent
fixed = (folder / 'stop-compact-browser-54.sh').read_bytes()
assert sha256(fixed).hexdigest() == '70efd6d6278f13e3c45c679db6759388b59b476d9f4069f213ab3fcd5cfecbd7'
tree = sys.argv[1]
assert re.fullmatch('[0-9a-f]{40}', tree)
assert len(sys.argv) in (2, 3)
name = sys.argv[2] if len(sys.argv) == 3 else 'compact-browser-d57.sh'
assert name in ('compact-browser-d57.sh', 'compact-fixed-d57.sh')
text = fixed.decode()


def replace_once(old, new):
    global text
    assert text.count(old) == 1, old
    text = text.replace(old, new)


pin = 'test "$(git write-tree)" = c372e41ac1c92d02556585c88f990a0d94bfb68b'
replace_once(pin, pin + f'''
sha256sum /work/in/viewer.patch | tee "$report/viewer.patch.sha256"
git apply --check --index /work/in/viewer.patch
git apply --index /work/in/viewer.patch
git write-tree | tee "$report/viewer-integrated.tree"
test "$(cat "$report/viewer-integrated.tree")" = {tree}
'''.rstrip())
replace_once('for(const item of ["good-resume"])', 'for(const item of ["resume", "good-resume"])')
replace_once("    let stopError;try{await view.stop()}catch(err){stopError=String(err)}", '''    const interruptURL = `${stack.url}/api/v1/agents/${encodeURIComponent(id)}/interrupts`;
    const stopRequests = [];
    page.on('request', request => {
      if (request.url() === interruptURL && request.method() === 'POST') stopRequests.push(request.postDataJSON());
    });
    let stopError;
    if (fault) {
      try { await view.stop(); } catch (err) { stopError = String(err); }
    } else {
      const stop = page.getByRole('button', {name: 'Stop', exact: true});
      await stop.evaluate(button => {
        button.dataset.w13TrustedClicks = '0';
        button.addEventListener('click', event => {
          if (event.isTrusted) button.dataset.w13TrustedClicks = String(Number(button.dataset.w13TrustedClicks) + 1);
        });
      });
      let release;
      const released = new Promise(resolve => { release = resolve; });
      await page.route(interruptURL, async route => {
        await released;
        await route.continue();
      });
      const stopping = view.stop().catch(err => { stopError = String(err); });
      try {
        const held = page.getByRole('button', {name: 'Stopping…', exact: true});
        await held.waitFor({state: 'visible', timeout: 4500});
        await waitFor('first browser Stop request', async () => stopRequests[0], 4500);
        assert.equal(await held.getAttribute('aria-disabled'), 'true');
        await held.click({force: true, timeout: 4500});
        assert.equal(await held.getAttribute('data-w13-trusted-clicks'), '2');
      } finally {
        release();
        await stopping;
        await page.unroute(interruptURL);
      }
      assert.equal(stopError, undefined);
    }
    assert.deepEqual(stopRequests.map(request => request.turn_id), [heldTurn]);
    log({id, mode, stopRequests});''')
replace_once("    const msg='W13-FOLLOW-'+crypto.randomUUID();const sent=await view.send(msg);", '''    const msg = 'W13-FOLLOW-' + crypto.randomUUID();
    const composer = page.getByTestId('agent-composer');
    const send = composer.getByRole('button', {name: 'Send', exact: true});
    const sendURL = `${stack.url}/api/v1/agents/${encodeURIComponent(id)}/messages`;
    const sendRequests = [];
    page.on('request', request => {
      if (request.url() === sendURL && request.method() === 'POST') sendRequests.push(request.postDataJSON());
    });
    let sent;
    if (fault) {
      sent = await view.send(msg);
    } else {
      await send.evaluate(button => {
        button.dataset.w13TrustedClicks = '0';
        button.addEventListener('click', event => {
          if (event.isTrusted) button.dataset.w13TrustedClicks = String(Number(button.dataset.w13TrustedClicks) + 1);
        });
      });
      let release;
      const released = new Promise(resolve => { release = resolve; });
      await page.route(sendURL, async route => {
        if (route.request().method() === 'POST') await released;
        await route.continue();
      });
      const submitting = view.send(msg);
      try {
        await waitFor('first browser Send request', async () => sendRequests[0], 6000);
        await send.click({force: true, timeout: 4500});
        assert.equal(await send.getAttribute('data-w13-trusted-clicks'), '2');
      } finally {
        release();
        try { sent = await submitting; } finally { await page.unroute(sendURL); }
      }
    }
    assert.deepEqual(sendRequests.map(request => request.body), [msg]);
    log({id, mode, sendRequests, stored: sent.id});''')
replace_once("    assert(final.attempt.accepted_as==='user_turn'&&final.attempt.accepted_at&&final.beforeMarker&&final.attempt.state==='sent'&&final.queued.data.length===0&&final.take&&final.inRollout&&final.users.length===1&&answer,'browser Send did not complete');\n    log({id,mode,verdict:'PASS'});", '''    assert(final.attempt.accepted_as==='user_turn'&&final.attempt.accepted_at&&final.beforeMarker&&final.attempt.state==='sent'&&final.queued.data.length===0&&final.take&&final.inRollout&&final.users.length===1&&answer,'browser Send did not complete');
    assert.equal(final.attempt.message_id, sent.id);
    assert.equal(final.attempt.session_id, id);
    assert.equal(final.attempt.attempt, 1);
    assert.ok(final.attempt.envelope_id);
    assert.equal(attempts().length, 1);
    await view.reload();
    assert(view.frames.some(row => row.mode === 'replay'));
    const user = page.getByText(msg, {exact: true});
    await user.waitFor({state: 'visible', timeout: 15000});
    assert.equal(await user.count(), 1);
    await page.getByText('W13-FINISHED', {exact: true}).last().waitFor({state: 'visible', timeout: 15000});
    const reconnected = await capture('after-reconnect');
    assert.deepEqual(reconnected.attempt, final.attempt);
    assert.deepEqual(reconnected.users, final.users);
    assert.equal(reconnected.calls.length, 1);
    assert(reconnected.beforeMarker && reconnected.take && reconnected.inRollout);
    log({id,mode,replayed:view.frames.filter(row => row.mode === 'replay').length,verdict:'PASS'});''')
if name == 'compact-fixed-d57.sh':
    replace_once(
        "old=Path('scripts/e2e/dispatch-live-requests.sh').read_text()\n",
        r'''old=Path('scripts/e2e/dispatch-live-requests.sh').read_text()
stages = {
    '  TMUX_BUILD_PREFIX="$scratch/tmux" bash "$root/scripts/e2e/lib/build-tmux.sh" >"$proof/logs/tmux.log" 2>&1':
        '  TMUX_BUILD_PREFIX="$scratch/tmux" timeout --kill-after=10s 720s bash "$root/scripts/e2e/lib/build-tmux.sh" 2>&1 | tee "$proof/logs/tmux.log"',
    'codex_install_pinned "$scratch/codex"':
        'printf "W13 setup: installing pinned Codex\n"\ncodex_install_pinned "$scratch/codex"',
    'build_pair "$root" "$current"':
        'printf "W13 setup: building candidate web and plugin\n"\nbuild_pair "$root" "$current"',
    'start_stack head ':
        'printf "W13 setup: starting isolated Dispatch stack\n"\nstart_stack head ',
}
for before, after in stages.items():
    assert old.count(before) == 1
    old=old.replace(before, after)
''',
    )
payload = folder / name
with payload.open('x') as output:
    output.write(text)
print(payload, sha256(payload.read_bytes()).hexdigest(), len(payload.read_bytes()))
