//! Stands in for `farside` (`programs/farside.lean`) and for the build service behind it, so that a test builds on a build
//! service without one. It speaks the protocol of `farside`: first one line that says what the service is, or why there is
//! none, and then a line for each request (`run`, `bring`, `holds`, `native`), with its `id`, in the order in which they end.
//! When its input ends, it ends, whatever still runs.
//!
//! The service is the directory that `LAKE_REMOTE_EXEC` names. It keeps each file that it got or made in `blobs`, by the
//! SHA-256 of its bytes, and the result of each action that ended well in `actions`, by a digest of all that the action is.
//! A test takes a file away there, or gives it other bytes, as a service does that loses or damages one. Each run has a
//! directory of its own below `work` with its inputs alone. A compile runs the `bin/lean` of `LAKE_REMOTE_EXEC_SYSROOT`, and
//! a native step its `bin/cc`: in the tests, the programs of `stand_in.rs`.
//!
//! As the real one does:
//! - An input that goes by its path is read, and checked against its digest, only where the service lacks that digest.
//! - An action that may take a result gets the one that the service has, whether its files are still there or not. One
//!   whose files the answer can not bring here runs once more past the results, and so does one whose runtime is another one
//!   now (exit status 78).
//! - Where the service lacks an input that goes by its digest alone, nothing runs, and the answer names it `missing`: the
//!   first such input, as the real one can name one of them.
//! - Each file that comes here is checked against its digest before it gets its name.
//!
//! What it leaves out: Lake's client, its processes, connections and retries, and `LAKE_REMOTE_EXEC_FALLBACK`; classes of
//! machines, limits of memory and time; the check of the compiler (`--require-compiler`), so no answer says that the image has
//! another build of Lean; and the files that Lake's launcher writes, which nobody here reads. The runtime comes from the file
//! `runtime` of the service, where it has one, and not from a probe. The compile gets its source on its input, as the stand-in
//! for Lean reads it. A file whose bytes do not have its digest goes at its first read, which fails without naming it
//! `missing`, as a store does that checks what it reads; after that it is missing. A question whether the service holds it
//! names it missing at once. A run is kept from nothing but the files of other runs.
//!
//! For the tests: `FARSIDE_LOG` is the file `LOG` of each compile (else `log` of the service), `FARSIDE_FAILS` names a target
//! whose request fails, and `FARSIDE_ENDS` one at whose request this program ends without an answer (`bring` and `holds` name
//! those requests).
#![allow(missing_docs)]

use serde_json::{Value, json};
use sha2::{Digest as _, Sha256};
use std::fs;
use std::io::{BufRead as _, BufReader, Read as _, Write as _};
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};

/// The exit status of a compile for which the service has another runtime than the request names (`FarSide.otherRuntime`).
const OTHER_RUNTIME: i32 = 78;

/// The runtime of a compile there where the service names none: the one that the stand-in for Lean states in its records.
const RUNTIME: &str = "0202020202020202020202020202020202020202020202020202020202020202";

/// Why a request failed: the service lacks an input, by its digest, or anything else.
enum Failed {
    Missing(String),
    Other(String),
}

type Done<T> = Result<T, Failed>;

fn other(error: impl std::fmt::Display) -> Failed {
    Failed::Other(format!("INTERNAL: {error}"))
}

impl Failed {
    fn answer(&self) -> Value {
        match self {
            Self::Missing(digest) => {
                json!({"error": format!("FAILED_PRECONDITION: the build service lacks {digest}"), "missing": [digest]})
            }
            Self::Other(why) => json!({"error": why, "missing": []}),
        }
    }
}

/// What an action gave.
struct Ran {
    exit: i32,
    stdout: String,
    stderr: String,
    cached: bool,
    /// The digest of each output, by its name there.
    outputs: Vec<(String, String)>,
}

impl Ran {
    fn answer(&self) -> Value {
        let other = (self.exit == OTHER_RUNTIME)
            .then_some("it has another Lean runtime now than when this build began, and the next build takes that one");
        json!({
            "exit": self.exit, "cached": self.cached, "stdout": self.stdout, "stderr": self.stderr, "other": other,
            "outputs": self.outputs,
        })
    }

    fn kept(&self) -> Value {
        json!({"exit": self.exit, "stdout": self.stdout, "stderr": self.stderr, "outputs": self.outputs})
    }

    fn of_kept(kept: &Value) -> Option<Self> {
        let outputs = serde_json::from_value(kept.get("outputs")?.clone()).ok()?;
        Some(Self {
            exit: i32::try_from(kept.get("exit")?.as_i64()?).ok()?,
            stdout: kept.get("stdout")?.as_str()?.to_owned(),
            stderr: kept.get("stderr")?.as_str()?.to_owned(),
            cached: true,
            outputs,
        })
    }
}

/// An input of an action: its name there, its digest, and whether it can be run.
struct Input {
    name: String,
    digest: String,
    can_run: bool,
}

/// What the service runs.
struct Action {
    /// The digest of all that the action is, by which the service keeps its result.
    key: String,
    inputs: Vec<Input>,
    /// The names of the files that count.
    outputs: Vec<String>,
    /// Whether the service may keep its result.
    may_keep: bool,
}

fn sha256(bytes: &[u8]) -> String {
    Sha256::digest(bytes).iter().map(|byte| format!("{byte:02x}")).collect()
}

/// The digest of bytes as the service names it: the SHA-256 and the size.
fn digest_of(bytes: &[u8]) -> String {
    format!("{}/{}", sha256(bytes), bytes.len())
}

/// Writes a file in one step, so that nobody finds a part of it.
fn put(path: &Path, bytes: &[u8], can_run: bool) -> std::io::Result<()> {
    static NEXT: AtomicU64 = AtomicU64::new(0);
    if let Some(dir) = path.parent() {
        fs::create_dir_all(dir)?;
    }
    let name = path.file_name().unwrap_or_default().to_string_lossy();
    let new = path.with_file_name(format!(".{name}.{}-{}", std::process::id(), NEXT.fetch_add(1, Ordering::Relaxed)));
    fs::write(&new, bytes)?;
    if can_run {
        fs::set_permissions(&new, fs::Permissions::from_mode(0o755))?;
    }
    fs::rename(&new, path)
}

fn text(value: &Value) -> Done<&str> {
    value.as_str().ok_or_else(|| Failed::Other(format!("INVALID_ARGUMENT: {value} is no text")))
}

fn strings(value: &Value) -> Vec<String> {
    value.as_array().into_iter().flatten().filter_map(Value::as_str).map(str::to_owned).collect()
}

/// The service, as the variables of Lake name it.
struct Service {
    endpoint: String,
    dir: PathBuf,
    sysroot: String,
    toolchain: String,
    launcher: PathBuf,
    launcher_digest: String,
    runtime: String,
    lazy: bool,
    most_at_once: usize,
    large: Vec<String>,
    log: PathBuf,
    fails: Option<String>,
    ends: Option<String>,
}

fn var(name: &str) -> Option<String> {
    std::env::var(name).ok().filter(|value| !value.trim().is_empty())
}

impl Service {
    fn open() -> Result<Self, String> {
        let endpoint = var("LAKE_REMOTE_EXEC").ok_or("LAKE_REMOTE_EXEC names no build service")?;
        let dir = PathBuf::from(endpoint.strip_prefix("file://").unwrap_or(&endpoint));
        let cannot = |why: String| format!("the build service at {endpoint} can not be used: {why}");
        if !dir.is_dir() {
            return Err(cannot("there is no such directory".to_owned()));
        }
        let toolchain =
            var("LAKE_REMOTE_EXEC_TOOLCHAIN").ok_or("LAKE_REMOTE_EXEC is set but LAKE_REMOTE_EXEC_TOOLCHAIN is not")?;
        let sysroot = var("LAKE_REMOTE_EXEC_SYSROOT").unwrap_or_else(|| dir.join("toolchain").display().to_string());
        let launcher = match var("LAKE_REMOTE_EXEC_LAUNCHER") {
            Some(launcher) => PathBuf::from(launcher),
            None => std::env::current_exe().map_err(|error| cannot(error.to_string()))?,
        };
        let bytes = fs::read(&launcher).map_err(|error| {
            format!("Lake's launcher, with which each compile on the build service starts, can not be read: {error}")
        })?;
        for part in ["blobs", "actions", "work"] {
            fs::create_dir_all(dir.join(part)).map_err(|error| cannot(error.to_string()))?;
        }
        let large = var("LAKE_REMOTE_EXEC_LARGE_MODULES").unwrap_or_default();
        let most_at_once = var("LAKE_REMOTE_EXEC_MAX_REQUESTS").and_then(|count| count.parse().ok()).unwrap_or(256);
        let service = Self {
            log: var("FARSIDE_LOG").map_or_else(|| dir.join("log"), PathBuf::from),
            endpoint: endpoint.clone(),
            sysroot,
            toolchain,
            launcher,
            launcher_digest: digest_of(&bytes),
            runtime: String::new(),
            lazy: var("LAKE_REMOTE_EXEC_LAZY").is_some_and(|lazy| ["1", "true"].contains(&lazy.trim())),
            most_at_once,
            large: large.split(',').map(str::trim).filter(|name| !name.is_empty()).map(str::to_owned).collect(),
            fails: var("FARSIDE_FAILS"),
            ends: var("FARSIDE_ENDS"),
            dir,
        };
        Ok(Self { runtime: service.runtime_now(), ..service })
    }

    /// The runtime of a compile there now.
    fn runtime_now(&self) -> String {
        let named = fs::read_to_string(self.dir.join("runtime")).ok();
        named.map_or_else(|| RUNTIME.to_owned(), |runtime| runtime.trim().to_owned())
    }

    /// What the requests for native code hold for every step: the tools of the image.
    fn tools(&self) -> Value {
        let cc = format!("{}/bin/cc", self.sysroot);
        json!([{"kind": "cCompile", "tool": cc, "args": ["-c"]}, {"kind": "linkShared", "tool": cc, "args": ["-shared"]}])
    }

    /// The first line.
    fn describe(&self) -> Value {
        let sysroot = &self.sysroot;
        let (sha256, size) = self.launcher_digest.split_once('/').expect("a digest has a size");
        json!({"service": {
            "endpoint": self.endpoint, "sysroot": sysroot,
            "env": [["LD_LIBRARY_PATH", format!("{sysroot}/lib/lean")], ["PATH", format!("{sysroot}/bin")]],
            "toolchain": self.toolchain, "is_fixed": self.toolchain.starts_with("sha256:"),
            "launcher": self.launcher, "launcher_sha256": sha256, "launcher_size": size.parse::<u64>().unwrap_or(0),
            "large": self.large, "timeout_secs": 600, "most_at_once": self.most_at_once, "lazy": self.lazy,
            "runtime": self.runtime, "tools": self.tools(),
        }})
    }

    fn blob(&self, digest: &str) -> PathBuf {
        self.dir.join("blobs").join(digest.split_once('/').map_or(digest, |(sha256, _)| sha256))
    }

    /// Whether the service has a file of this digest, as far as its size says: what a question for missing files finds.
    fn has(&self, digest: &str) -> bool {
        let size = digest.split_once('/').map(|(_, size)| size);
        let meta = fs::metadata(self.blob(digest));
        meta.is_ok_and(|meta| meta.is_file() && size == Some(meta.len().to_string().as_str()))
    }

    /// Keeps these bytes, and gives their digest.
    fn keep(&self, bytes: &[u8]) -> Done<String> {
        let digest = digest_of(bytes);
        if !self.has(&digest) {
            put(&self.blob(&digest), bytes, false).map_err(other)?;
        }
        Ok(digest)
    }

    /// The bytes of a file that the service keeps, checked against their digest. Where they are other ones, the file goes.
    fn read(&self, digest: &str) -> Done<Vec<u8>> {
        let blob = self.blob(digest);
        let Ok(bytes) = fs::read(&blob) else { return Err(Failed::Missing(digest.to_owned())) };
        if digest_of(&bytes) != digest {
            let _ = fs::remove_file(&blob);
            return Err(Failed::Other(format!("DATA_LOSS: the build service had other bytes for {digest}")));
        }
        Ok(bytes)
    }

    /// Sends the file at this path where the service lacks its digest. The client sends none whose bytes are not those of the
    /// digest.
    fn send(&self, path: &str, digest: &str) -> Done<()> {
        if self.has(digest) {
            return Ok(());
        }
        let bytes = fs::read(path).map_err(|error| Failed::Other(format!("INVALID_ARGUMENT: {path}: {error}")))?;
        if digest_of(&bytes) != digest {
            return Err(Failed::Other(format!("INVALID_ARGUMENT: {path} does not have the digest {digest}")));
        }
        self.keep(&bytes).map(drop)
    }

    /// Brings these files here, each with its digest, where it goes, and whether it can be run.
    fn bring(&self, files: &[(String, PathBuf, bool)]) -> Done<()> {
        for (digest, path, can_run) in files {
            let bytes = self.read(digest)?;
            put(path, &bytes, *can_run).map_err(other)?;
        }
        Ok(())
    }

    /// A directory of its own for a run.
    fn work(&self) -> PathBuf {
        static NEXT: AtomicU64 = AtomicU64::new(0);
        let name = format!("{}-{}", std::process::id(), NEXT.fetch_add(1, Ordering::Relaxed));
        self.dir.join("work").join(name)
    }

    /// Runs an action, or gives the result that the service has for it where `skip` does not forbid that. `run` runs it in a
    /// directory with its inputs.
    fn act(&self, action: &Action, skip: bool, run: impl Fn(&Path) -> Done<(i32, String, String)>) -> Done<Ran> {
        let Action { key, inputs, outputs, may_keep } = action;
        let kept = self.dir.join("actions").join(key);
        let had = (!skip).then(|| fs::read(&kept).ok()).flatten();
        if let Some(ran) = had.and_then(|bytes| Ran::of_kept(&serde_json::from_slice(&bytes).ok()?)) {
            return Ok(ran);
        }
        if let Some(first) = inputs.iter().find(|input| !self.has(&input.digest)) {
            return Err(Failed::Missing(first.digest.clone()));
        }
        let dir = self.work();
        let ran = (|| {
            for input in inputs {
                put(&dir.join(&input.name), &self.read(&input.digest)?, input.can_run).map_err(other)?;
            }
            for output in outputs {
                fs::create_dir_all(dir.join(output).parent().unwrap_or(&dir)).map_err(other)?;
            }
            let (exit, stdout, stderr) = run(&dir)?;
            let mut made = Vec::new();
            for name in outputs {
                if let Ok(bytes) = fs::read(dir.join(name)) {
                    made.push((name.clone(), self.keep(&bytes)?));
                }
            }
            Ok(Ran { exit, stdout, stderr, cached: false, outputs: made })
        })();
        let _ = fs::remove_dir_all(&dir);
        let ran = ran?;
        if ran.exit == 0 && *may_keep {
            put(&kept, ran.kept().to_string().as_bytes(), false).map_err(other)?;
        }
        Ok(ran)
    }

    /// Does what Lake's launcher does with the command of a compile: it sets the variables that the command names, and runs the
    /// program after `--`, which gets its source on its input.
    fn launch(&self, dir: &Path, argv: &[String]) -> Done<(i32, String, String)> {
        let mut at = 1;
        let mut env = Vec::new();
        while let Some((name, value)) = argv.get(at).and_then(|arg| arg.split_once('=')) {
            if name.starts_with('-') {
                break;
            }
            env.push((name, value));
            at += 1;
        }
        while argv.get(at).is_some_and(|arg| arg != "--") {
            at += 1;
        }
        let Some(program) = argv.get(at + 1) else {
            return Err(Failed::Other("INVALID_ARGUMENT: no program".to_owned()));
        };
        let args = &argv[at + 2..];
        let now = self.runtime_now();
        if let Some(asked) =
            args.iter().find_map(|arg| arg.strip_prefix("--require-runtime=")).filter(|asked| *asked != now)
        {
            return Ok((OTHER_RUNTIME, String::new(), format!("the runtime here is {now}, and not {asked}\n")));
        }
        let source = args.iter().find(|arg| arg.ends_with(".lean") && dir.join(arg).is_file());
        let source = source.map(|source| fs::read(dir.join(source))).transpose().map_err(other)?.unwrap_or_default();
        let mut command = Command::new(program);
        command.args(args).current_dir(dir).env_clear().envs(env).env("LOG", &self.log);
        let child = command.stdin(Stdio::piped()).stdout(Stdio::piped()).stderr(Stdio::piped()).spawn();
        let mut child = child.map_err(|error| other(format!("{program}: {error}")))?;
        let mut to = child.stdin.take().expect("it is a pipe");
        let writes = std::thread::spawn(move || to.write_all(&source));
        let out = wait(&mut child).map_err(other)?;
        let _ = writes.join();
        Ok(out)
    }

    fn compile(&self, request: &Value, behind: &[Vec<u8>], listed: &str) -> Done<Ran> {
        let run = &request["run"];
        let mut inputs = Vec::new();
        for input in run["inputs"].as_array().into_iter().flatten() {
            let digest = text(input.get("digest").or_else(|| input.get("expectedDigest")).unwrap_or(&Value::Null))?;
            if let Some(path) = input.get("path").and_then(Value::as_str) {
                self.send(path, digest)?;
            }
            let can_run = input.get("executable").and_then(Value::as_bool).unwrap_or(false);
            inputs.push(Input { name: text(&input["rel"])?.to_owned(), digest: digest.to_owned(), can_run });
        }
        for line in listed.lines().filter(|line| !line.is_empty()) {
            let (name, digest) = match line.split('\t').collect::<Vec<_>>()[..] {
                [name, digest] => (name, digest),
                [name, digest, path] => {
                    self.send(path, digest)?;
                    (name, digest)
                }
                _ => return Err(Failed::Other(format!("an input has no name, digest and path: {line}"))),
            };
            inputs.push(Input { name: name.to_owned(), digest: digest.to_owned(), can_run: false });
        }
        let named = request["texts"].as_array().into_iter().flatten();
        for (of, bytes) in named.zip(behind) {
            let can_run = of[1][1].as_bool().unwrap_or(false);
            inputs.push(Input { name: text(&of[0])?.to_owned(), digest: self.keep(bytes)?, can_run });
        }
        let mut all: Vec<(&str, &str, bool)> =
            inputs.iter().map(|input| (input.name.as_str(), input.digest.as_str(), input.can_run)).collect();
        all.sort_unstable();
        let action = json!({
            "argv": run["argv"], "env": run["env"], "inputs": all, "inputAliases": run["inputAliases"],
            "inputDirs": run["inputDirs"], "outputs": run["outputs"], "platform": run["platform"],
        });
        let key = sha256(action.to_string().as_bytes());
        let argv = strings(&run["argv"]);
        let discarded = strings(&run["discardOutputs"]);
        let outputs: Vec<String> =
            strings(&run["outputs"]).into_iter().filter(|name| !discarded.contains(name)).collect();
        let aliases: Vec<Vec<String>> = serde_json::from_value(run["inputAliases"].clone()).unwrap_or_default();
        let fetched: Vec<(String, String)> = serde_json::from_value(request["put"].clone()).unwrap_or_default();
        let action = Action { key, inputs, outputs, may_keep: run["doNotCache"] != true };
        let send = |skip: bool| {
            self.act(&action, skip, |dir| {
                for alias in &aliases {
                    if let [name, of] = &alias[..] {
                        put(&dir.join(name), &fs::read(dir.join(of)).map_err(other)?, false).map_err(other)?;
                    }
                }
                self.launch(dir, &argv)
            })
        };
        let mut ran = send(run["skipCacheLookup"] == true)?;
        // Another machine of the service can have the runtime that the request names.
        for _ in 0..2 {
            if ran.exit != OTHER_RUNTIME {
                break;
            }
            ran = send(true)?;
        }
        for is_last in [false, true] {
            if ran.exit != 0 {
                return Ok(ran);
            }
            let files: Vec<(String, PathBuf, bool)> = fetched
                .iter()
                .filter_map(|(name, path)| {
                    let (_, digest) = ran.outputs.iter().find(|(output, _)| output == name)?;
                    Some((digest.clone(), PathBuf::from(path), false))
                })
                .collect();
            match self.bring(&files) {
                Ok(()) => return Ok(ran),
                Err(Failed::Missing(_)) if !is_last => ran = send(true)?,
                Err(failed) => return Err(failed),
            }
        }
        Ok(ran)
    }

    /// A step that makes native code. Its file stays there.
    fn make(&self, native: &Value) -> Done<Ran> {
        let (kind, name) = (text(&native["kind"])?, text(&native["name"])?);
        let args = strings(&native["args"]);
        let mut inputs = Vec::new();
        for input in native["inputs"].as_array().into_iter().flatten() {
            let digest = text(&input[1][0])?;
            if let Some(path) = input[1][1].as_str() {
                self.send(path, digest)?;
            }
            inputs.push(Input { name: text(&input[0])?.to_owned(), digest: digest.to_owned(), can_run: false });
        }
        let all: Vec<(&str, &str)> = inputs.iter().map(|input| (input.name.as_str(), input.digest.as_str())).collect();
        let key = sha256(json!(["native", kind, name, all, args, self.tools()]).to_string().as_bytes());
        let mut command: Vec<String> = match kind {
            "cCompile" => {
                let first =
                    inputs.first().ok_or_else(|| Failed::Other("a compile of C code needs its code".to_owned()))?;
                vec!["-c".to_owned(), "-o".to_owned(), name.to_owned(), first.name.clone()]
            }
            "linkShared" | "linkSharedLibrary" => {
                let mut command = vec!["-shared".to_owned(), "-o".to_owned(), name.to_owned()];
                command.extend(inputs.iter().map(|input| input.name.clone()));
                command
            }
            kind => return Err(Failed::Other(format!("there is no native step {kind}"))),
        };
        command.extend(args);
        let (cc, path) = (format!("{}/bin/cc", self.sysroot), format!("{}/bin", self.sysroot));
        let action = Action { key, inputs, outputs: vec![name.to_owned()], may_keep: true };
        self.act(&action, native["is_new"] == true, |dir| {
            let mut tool = Command::new(&cc);
            tool.args(&command).current_dir(dir).env_clear().env("PATH", &path);
            let child = tool.stdin(Stdio::null()).stdout(Stdio::piped()).stderr(Stdio::piped()).spawn();
            wait(&mut child.map_err(|error| other(format!("{cc}: {error}")))?).map_err(other)
        })
    }

    /// Whether the service has these files. A machine reads each one, so that one with other bytes is missing too.
    fn holds(&self, digests: &[String]) -> Done<()> {
        match digests.iter().find(|digest| !self.has(digest) || self.read(digest).is_err()) {
            Some(digest) => Err(Failed::Missing(digest.clone())),
            None => Ok(()),
        }
    }

    fn answer(&self, request: &Value, behind: &[Vec<u8>], listed: &str) -> Value {
        let target = if request.get("bring").is_some() {
            "bring"
        } else if request.get("holds").is_some() {
            "holds"
        } else {
            let of = request.get("native").unwrap_or(&request["run"]);
            of["target"].as_str().unwrap_or_default()
        };
        if self.ends.as_deref() == Some(target) {
            std::process::exit(1);
        }
        if self.fails.as_deref() == Some(target) {
            return Failed::Other(format!("INTERNAL: the test makes the request for {target} fail")).answer();
        }
        let done = if let Some(files) = request.get("bring") {
            let files: Vec<(String, (String, bool))> = serde_json::from_value(files.clone()).unwrap_or_default();
            let files: Vec<_> =
                files.into_iter().map(|(digest, (path, can_run))| (digest, path.into(), can_run)).collect();
            self.bring(&files).map(|()| json!({}))
        } else if let Some(digests) = request.get("holds") {
            self.holds(&strings(digests)).map(|()| json!({}))
        } else if let Some(native) = request.get("native") {
            self.make(native).map(|ran| ran.answer())
        } else {
            self.compile(request, behind, listed).map(|ran| ran.answer())
        };
        done.unwrap_or_else(|failed| failed.answer())
    }
}

/// Waits for a program, and gives its exit status and what it said.
fn wait(child: &mut std::process::Child) -> std::io::Result<(i32, String, String)> {
    let (mut stdout, mut stderr) = (child.stdout.take(), child.stderr.take());
    let errors = std::thread::spawn(move || {
        let mut text = String::new();
        if let Some(from) = stderr.as_mut() {
            let _ = from.read_to_string(&mut text);
        }
        text
    });
    let mut out = String::new();
    if let Some(from) = stdout.as_mut() {
        from.read_to_string(&mut out)?;
    }
    let status = child.wait()?;
    Ok((status.code().unwrap_or(-1), out, errors.join().unwrap_or_default()))
}

/// Writes one line of the answers.
fn say(line: &Value) {
    let mut out = std::io::stdout().lock();
    if out.write_all(format!("{line}\n").as_bytes()).and_then(|()| out.flush()).is_err() {
        // Nobody reads the answers any more.
        std::process::exit(0);
    }
}

/// The texts that stand behind the line of a request, and the list of its other inputs.
fn behind(from: &mut impl std::io::Read, request: &Value) -> std::io::Result<(Vec<Vec<u8>>, String)> {
    if ["bring", "holds", "native"].iter().any(|kind| request.get(kind).is_some()) {
        return Ok((Vec::new(), String::new()));
    }
    let mut read = |size: u64| {
        let mut bytes = Vec::new();
        from.take(size).read_to_end(&mut bytes)?;
        if bytes.len() as u64 == size {
            Ok(bytes)
        } else {
            Err(std::io::Error::new(std::io::ErrorKind::UnexpectedEof, "the input ended in a request"))
        }
    };
    let sizes = request["texts"].as_array().into_iter().flatten().map(|of| of[1][0].as_u64().unwrap_or(0));
    let texts = sizes.map(&mut read).collect::<std::io::Result<Vec<_>>>()?;
    let listed = read(request["listed"].as_u64().unwrap_or(0))?;
    Ok((texts, String::from_utf8_lossy(&listed).into_owned()))
}

fn main() {
    let service = match Service::open() {
        Ok(service) => service,
        Err(why) => {
            say(&json!({"error": why}));
            std::process::exit(1);
        }
    };
    say(&service.describe());
    let service = Arc::new(service);
    let mut input = BufReader::new(std::io::stdin().lock());
    loop {
        let mut line = String::new();
        if input.read_line(&mut line).is_ok_and(|size| size == 0) || line.is_empty() {
            // Without a wait for what still runs: nobody reads its answer.
            std::process::exit(0);
        }
        let request: Value = serde_json::from_str(&line).expect("each request is a line of JSON");
        let (texts, listed) = behind(&mut input, &request).expect("what stands behind a request comes");
        let service = service.clone();
        std::thread::spawn(move || {
            let mut reply = service.answer(&request, &texts, &listed);
            reply["id"] = request["id"].clone();
            say(&reply);
        });
    }
}
