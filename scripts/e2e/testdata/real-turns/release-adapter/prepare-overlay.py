import argparse
from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess
import tarfile


CANDIDATE = '399f783af661eb4ec9d5489793411b889cd3bcde'
ADAPTER = Path(__file__).resolve().parent
PACKAGE = Path('packages/daemon/internal/daemon')
ARCHIVE = ADAPTER.parent / 'wake-task-graph-overlay-v7.tar.gz'
REPLACEMENT = {}


def change(path, before, after):
    data = REPLACEMENT[path]
    if data.count(before) != 1:
        raise ValueError(f'{path}: expected one occurrence of {before!r}, found {data.count(before)}')
    REPLACEMENT[path] = data.replace(before, after, 1)


def add_changes():
    runtime = PACKAGE / 'localruntime_live_test.go'
    change(runtime, '\tdone        chan struct{}\n', '\tdone        chan struct{}\n\treleasedWake *wakeReleasedWorker\n')
    change(runtime, '\tompProfiles                    map[string]string\n', '\tompProfiles                    map[string]string\n\twakeReleasedLauncher           string\n\twakeReleasedModelURLs          map[string][]string\n')
    change(runtime, 'if err := syscall.Kill(-pane.pid, syscall.SIGKILL); err != nil {', 'if err := r.signalPane(pane, syscall.SIGKILL); err != nil {')
    change(runtime, '\t\t_ = syscall.Kill(-pane.pid, syscall.SIGKILL)\n', '''\t\tif pane.releasedWake == nil {
			_ = syscall.Kill(-pane.pid, syscall.SIGKILL)
		} else if pane.running() {
			_ = pane.releasedWake.signal(syscall.SIGKILL)
		}
''')
    change(runtime, '\tcmd := exec.Command(argv[0], argv[1:]...)\n', '''\tif r.wakeReleasedLauncher != "" && !standIn {
		env = append(env, pairs...)
		env = append(env, "XDG_STATE_HOME="+stateHome)
		pane, err := r.startReleasedWakeWorker(ctx, spec, window, workDir, stateHome, logPath, logFile, argv, env, files)
		if err != nil {
			logFile.Close()
			return runtime.Locator{}, err
		}
		r.mu.Lock()
		r.panes[spec.Claim] = pane
		r.started = append(r.started, pane)
		r.mu.Unlock()
		return pane.locator, nil
	}
	cmd := exec.Command(argv[0], argv[1:]...)
''')
    change(runtime, '\t_ = r.kill(-pane.pid, syscall.SIGTERM)\n', '\t_ = r.signalPane(pane, syscall.SIGTERM)\n')
    change(runtime, '\t_ = r.kill(-pane.pid, syscall.SIGKILL)\n', '\t_ = r.signalPane(pane, syscall.SIGKILL)\n')
    change(runtime, 'func (r *localRuntime) kill(pid int, sig syscall.Signal) error {', '''func (r *localRuntime) signalPane(pane *localPane, sig syscall.Signal) error {
	if pane.releasedWake != nil {
		return pane.releasedWake.signal(sig)
	}
	return r.kill(-pane.pid, sig)
}

func (r *localRuntime) kill(pid int, sig syscall.Signal) error {''')
    plugin = PACKAGE / 'wake_pacing_plugin_live_test.go'
    change(plugin, '\twakePluginConfigureRig(t, r)\n\treturn r\n}', '''\tr.rt.wakeReleasedLauncher = os.Getenv(wakeReleasedLauncherEnv)
	if r.rt.wakeReleasedLauncher != "" {
		if !filepath.IsAbs(r.rt.wakeReleasedLauncher) {
			t.Fatalf("%s must name the private launcher by absolute path", wakeReleasedLauncherEnv)
		}
		r.rt.wakeReleasedModelURLs = map[string][]string{}
	}
	wakePluginConfigureRig(t, r)
	return r
}''')
    change(plugin, '\tvar providers, enabled strings.Builder\n', '''\tif r.rt.wakeReleasedLauncher != "" {
		for _, model := range models {
			r.rt.wakeReleasedModelURLs[profile] = append(r.rt.wakeReleasedModelURLs[profile], model.url)
		}
	}
	var providers, enabled strings.Builder
''')
    change(plugin, '\tcmd := exec.Command(r.rt.ompForProfile(profile), "config", "list")\n', '''\tif r.rt.wakeReleasedLauncher != "" {
		return
	}
	cmd := exec.Command(r.rt.ompForProfile(profile), "config", "list")
''')
    first = PACKAGE / 'wake_pacing_first_start_live_test.go'
    refresh = PACKAGE / 'wake_pacing_refresh_graph_live_test.go'
    for path in (first, refresh):
        change(path, '\tinstallProofPluginsFrom(t, oldRoot, "", work, oldHome, oldProfile, r.rt.ompForProfile(oldProfile))\n', '''\tif r.rt.wakeReleasedLauncher == "" {
		installProofPluginsFrom(t, oldRoot, "", work, oldHome, oldProfile, r.rt.ompForProfile(oldProfile))
	}
''')
    change(refresh, '\t"fmt"\n', '\t"fmt"\n\t"os"\n')
    change(refresh, '\tvar controllerPane *localPane\n', '''\tif r.rt.wakeReleasedLauncher != "" && os.Getenv(wakeReleasedRehearsalEnv) == "1" {
		if registered != nil || variant.controller || variant.background {
			r.fails("rehearsal-selection", "use loaded-old-plugin-controller-false")
		}
		events, processes, unmatched := f.measure(endpoints...)
		if len(unmatched) != 0 || len(processes) != len(workers) || len(events) != 4*len(workers) {
			r.fails("old-to-old-launch-evidence", "unmatched %v, %d processes, %d events", unmatched, len(processes), len(events))
		}
		wakePluginEvidence(r, "old-to-old-rehearsal.json", map[string]any{"qualification": "rehearsal only", "processes": processes, "events": events})
		return
	}
	var controllerPane *localPane
''')
    change(refresh, '\t\tif w.old {\n\t\t\twant = oldContract\n', '\t\tif w.old || r.rt.wakeReleasedLauncher != "" && os.Getenv(wakeReleasedRehearsalEnv) == "1" {\n\t\t\twant = oldContract\n')
    graph = PACKAGE / 'wake_pacing_graph_live_test.go'
    change(graph, '\tOMPPath     string      `json:"omp_executable"`\n', '\tOMPPath     string      `json:"omp_executable"`\n\tReleasedWorker *wakeReleasedProcess `json:"released_worker,omitempty"`\n')
    change(graph, '\t\tif f.rt.ompProfiles[wakePluginOldProfile] != ""', '''\t\tif pane.releasedWake != nil {
			p.OMPProfile, p.OMPPath = pane.releasedWake.profile, pane.releasedWake.OMP
			p.ReleasedWorker = &pane.releasedWake.wakeReleasedProcess
		}
		if pane.releasedWake == nil && f.rt.ompProfiles[wakePluginOldProfile] != ""''')
    change(graph, '\t"maps"\n', '\t"maps"\n\t"os"\n')
    change(graph, '\twakePluginEvidence(f.rig, "wake-launch-trace.json", map[string]any{"commit": wakePluginCommand(f.rig, proofCheckoutRoot(f.t), "git", "rev-parse", "HEAD"), "events": events})\n', '''\tcommit := wakePluginCommand(f.rig, proofCheckoutRoot(f.t), "git", "rev-parse", "HEAD")
	if f.rt.wakeReleasedLauncher != "" && os.Getenv(wakeReleasedRehearsalEnv) == "1" {
		wakePluginEvidence(f.rig, "wake-rehearsal-trace.json", map[string]any{"candidate_commit": commit, "qualification": "old image in both slots", "events": events})
	} else {
		wakePluginEvidence(f.rig, "wake-launch-trace.json", map[string]any{"commit": commit, "events": events})
	}
''')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('checkout', type=Path)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    checkout, output = args.checkout.resolve(), args.output.resolve()
    if not output.is_relative_to(ADAPTER):
        parser.error('writes must stay under the private release adapter directory')
    revision = subprocess.check_output(['git', '-C', str(checkout), 'rev-parse', 'HEAD'],
                                       text=True, env={**os.environ, 'GIT_NO_LAZY_FETCH': '1'}).strip()
    if revision != CANDIDATE:
        parser.error(f'checkout is {revision}, expected selected daemon {CANDIDATE}')
    stock = PACKAGE / 'localruntime_live_test.go'
    source_hashes = {str(stock): sha256((checkout / stock).read_bytes()).hexdigest()}
    REPLACEMENT[stock] = (checkout / stock).read_text()
    if '\tompProfiles ' not in REPLACEMENT[stock]:
        subprocess.run(['git', '-C', str(checkout), 'apply', '--check', str(ADAPTER.parent / 'localruntime-native-executable-v7.patch')], check=True)
        parser.error('apply the archived localruntime-native-executable-v7.patch in the owned 399f checkout before generating the release overlay')
    archived_revision = '16bde522c8a63ec955e8437626fe0f03c2b17141'
    archived_settings = PACKAGE / 'wake_pacing_first_start_test.go'
    archived = subprocess.check_output(
        ['git', '-C', str(checkout), 'show', f'{archived_revision}:{archived_settings}'],
        env={**os.environ, 'GIT_NO_LAZY_FETCH': '1'},
    )
    source_hashes[str(archived_settings)] = sha256(archived).hexdigest()
    REPLACEMENT[archived_settings] = archived.decode()
    with tarfile.open(ARCHIVE) as archive:
        for member in archive:
            if not member.isfile():
                continue
            path = Path(member.name)
            if path.is_absolute() or '..' in path.parts:
                parser.error(f'unsafe archive path {path}')
            raw = archive.extractfile(member).read()
            source_hashes[str(path)] = sha256(raw).hexdigest()
            REPLACEMENT[path] = raw.decode()
    add_changes()
    new = PACKAGE / 'wake_pacing_released_worker_live_test.go'
    REPLACEMENT[new] = (ADAPTER / new.name).read_text()
    output.mkdir(parents=True, exist_ok=False)
    files = {}
    for name, body in REPLACEMENT.items():
        copy = output / name
        copy.parent.mkdir(parents=True, exist_ok=True)
        copy.write_text(body)
        if name.suffix == '.go':
            files[str(checkout / name)] = str(copy)
    (output / 'overlay.json').write_text(json.dumps({'Replace': files}, indent=2) + '\n')
    (output / 'sources.json').write_text(json.dumps({
        'candidate': revision, 'fixture': str(ARCHIVE), 'fixture_sha256': sha256(ARCHIVE.read_bytes()).hexdigest(),
        'original_archive_commit': archived_revision,
        'inputs': source_hashes, 'overlay': {str(p): sha256(s.encode()).hexdigest() for p, s in REPLACEMENT.items()},
        'worker_launcher_sha256': sha256((ADAPTER / 'released-worker.py').read_bytes()).hexdigest(),
    }, indent=2) + '\n')


if __name__ == '__main__':
    main()
