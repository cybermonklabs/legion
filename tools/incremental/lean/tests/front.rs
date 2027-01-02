//! The program `lake`: what goes to `leanplug`, what goes to Lake and as it came, and that nobody reads an error that Lake would not
//! give. Shell scripts stand in for both.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

use std::fs::{self, File};
use std::os::unix::fs::PermissionsExt as _;
use std::os::unix::process::{CommandExt as _, ExitStatusExt as _};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Output, Stdio};
use std::sync::{PoisonError, RwLock};
use std::time::{Duration, Instant};

struct Pack(PathBuf);

impl Drop for Pack {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

/// Nobody can start a file that is open for writing, and a process that another test starts in that moment has it open too until its
/// own `exec`. So no test writes a program while another one starts one.
static STARTS: RwLock<()> = RwLock::new(());

fn start(command: &mut Command) -> Child {
    let _starts = STARTS.read().unwrap_or_else(PoisonError::into_inner);
    command.spawn().unwrap()
}

fn output(command: &mut Command) -> Output {
    start(command.stdout(Stdio::piped()).stderr(Stdio::piped())).wait_with_output().unwrap()
}

fn program(file: &Path, text: &str) {
    let _writes = STARTS.write().unwrap_or_else(PoisonError::into_inner);
    fs::write(file, format!("#!/bin/sh\n{text}\n")).unwrap();
    fs::set_permissions(file, fs::Permissions::from_mode(0o755)).unwrap();
}

impl Pack {
    /// A pack whose `leanplug` is this script, a toolchain whose Lake says what it got and is named by a link in another directory,
    /// and a project.
    fn new(name: &str, leanplug: &str) -> Self {
        let dir = std::env::temp_dir().join(format!("leanplug-front-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        for part in ["pack", "tc/bin", "tc/lib/lean", "shim/bin", "project", "home"] {
            fs::create_dir_all(dir.join(part)).unwrap();
        }
        let this = Self(dir.canonicalize().unwrap());
        {
            let _writes = STARTS.write().unwrap_or_else(PoisonError::into_inner);
            fs::copy(env!("CARGO_BIN_EXE_lake"), this.0.join("pack/lake")).unwrap();
        }
        program(&this.0.join("pack/leanplug"), leanplug);
        program(
            &this.0.join("tc/bin/lake"),
            r#"echo "Lake got $* in $(pwd) with ${LEAN_SYSROOT-no} ${LAKE_PACK_LAKE-no}"; exit ${LAKE_ENDS:-0}"#,
        );
        std::os::unix::fs::symlink(this.0.join("tc/bin/lake"), this.0.join("shim/bin/.lake-real")).unwrap();
        fs::write(this.0.join("tc/lib/lean/libLake_shared.so"), "the library").unwrap();
        fs::write(this.0.join("project/lakefile.toml"), "").unwrap();
        this
    }

    fn lake(&self, args: &[&str]) -> Command {
        let mut command = Command::new(self.0.join("pack/lake"));
        command
            .args(args)
            .current_dir(self.0.join("project"))
            .env("LAKE_PACK_LAKE", self.0.join("shim/bin/.lake-real"));
        command.env("HOME", self.0.join("home")).env("LEAN_SYSROOT", "/other").stdin(Stdio::null());
        for name in ["LAKE_CACHE_DIR", "XDG_CACHE_HOME", "LAKE_USAGE_KEEP", "LAKE_REMOTE_EXEC", "LAKE_NO_BUILD_LOCK"] {
            command.env_remove(name);
        }
        command
    }

    fn says(&self, args: &[&str]) -> (i32, String, String) {
        said(output(&mut self.lake(args)))
    }

    fn lock(&self) -> File {
        fs::create_dir_all(self.0.join("project/.lake")).unwrap();
        File::options().append(true).create(true).open(self.0.join("project/.lake/build.lock")).unwrap()
    }

    /// What Lake says of these arguments.
    fn lakes(&self, args: &str) -> String {
        format!("Lake got {args} in {} with /other no\n", self.0.join("project").display())
    }
}

fn said(output: Output) -> (i32, String, String) {
    let text = |bytes| String::from_utf8(bytes).unwrap();
    (output.status.code().unwrap_or(-1), text(output.stdout), text(output.stderr))
}

fn until(what: &str, mut is_so: impl FnMut() -> bool) {
    let began = Instant::now();
    while !is_so() {
        assert!(began.elapsed() < Duration::from_secs(60), "{what} never came");
        std::thread::sleep(Duration::from_millis(5));
    }
}

#[test]
fn a_build_goes_to_leanplug_and_ends_as_it_ended() {
    let pack = Pack::new("build", r#"echo "$* | ${PATH%%:*} | ${LEAN_SYSROOT-no} | ${LAKE_PACK_LAKE-no}"; exit 1"#);
    let (code, out, err) = pack.says(&["build", "Look.A", "-q"]);
    let (root, home) = (pack.0.join("tc/bin"), pack.0.join("home/.cache/leanplug"));
    let (root, home) = (root.display(), home.display());
    assert_eq!(out, format!("run --as-lake --store {home} --root . --quiet Look.A | {root} | no | no\n"));
    assert_eq!(code, 1, "a build that failed is no reason to ask Lake");
    assert!(err.starts_with("lake: this build runs with the pack (leanplug ") && err.lines().count() == 1, "{err}");
    assert_eq!(fs::read_link(pack.0.join("pack/toolchain")).unwrap(), pack.0.join("tc"));
}

/// Who wraps `lake` has his own beside the link to Lake, and a lakefile that starts `lake` by its name finds that one, as with
/// Lake. The `lean` there has to be the toolchain's, as the programs of the pack take the first one.
#[test]
fn a_lake_inside_a_build_is_the_one_beside_the_link_to_lake() {
    let pack = Pack::new("beside", r#"echo "${PATH%%:*}""#);
    let (lean, shim, own) = (pack.0.join("shim/bin/lean"), pack.0.join("shim/bin"), pack.0.join("tc/bin"));
    let first = |dir: &Path| (0, format!("{}\n", dir.display()));
    let says = || {
        let (code, out, _) = pack.says(&["build"]);
        (code, out)
    };
    program(&own.join("lean"), "");
    assert_eq!(says(), first(&own), "no lean lies there");
    program(&lean, "");
    assert_eq!(says(), first(&own), "the lean that lies there is another one");
    fs::remove_file(&lean).unwrap();
    std::os::unix::fs::symlink(own.join("lean"), &lean).unwrap();
    assert_eq!(says(), first(&shim));
}

#[test]
fn what_leanplug_does_not_do_goes_to_lake_as_it_came() {
    let pack = Pack::new("other", "echo leanplug; exit 0");
    for args in [&["env", "printenv"][..], &["build", "+A:olean"], &["--version"], &["build", "--no-build"]] {
        assert_eq!(pack.says(args), (0, pack.lakes(&args.join(" ")), String::new()));
    }
    // No project: Lake says it.
    fs::remove_file(pack.0.join("project/lakefile.toml")).unwrap();
    assert_eq!(pack.says(&["build"]), (0, pack.lakes("build"), String::new()));
}

#[test]
fn a_leanplug_that_can_not_say_what_became_of_the_build_gives_it_to_lake() {
    for (name, script) in [
        ("gives", "exit 86"),
        ("usage", "exit 2"),
        ("panic", "exit 101"),
        ("crash", "kill -SEGV $$"),
        ("killed", "kill -KILL $$"),
    ] {
        let pack = Pack::new(name, script);
        let (code, out, err) = said(output(pack.lake(&["build", "Look"]).env("LAKE_ENDS", "3")));
        assert_eq!((code, out), (3, pack.lakes("build Look")), "{name}: {err}");
        assert!(!err.contains("error"), "{err}");
        assert!(pack.lock().try_lock().is_ok(), "{name}: Lake would wait for the lock");
    }
    let pack = Pack::new("none", "");
    fs::remove_file(pack.0.join("pack/leanplug")).unwrap();
    assert_eq!(pack.says(&["build"]).1, pack.lakes("build"));
}

#[test]
fn a_setting_that_keeps_nothing_is_for_lake() {
    let pack = Pack::new("keep", "echo leanplug");
    let (_, out, err) = said(output(pack.lake(&["build"]).env("LAKE_USAGE_KEEP", "off")));
    assert_eq!(out, pack.lakes("build"));
    assert!(err.contains("LAKE_USAGE_KEEP"), "{err}");
}

#[test]
fn a_variable_that_names_this_program_names_lake_in_all_that_it_starts() {
    let pack = Pack::new("inside", r#"echo "leanplug: $INNER $OTHER"; "$INNER" env inside; exit ${ENDS:-0}"#);
    let lake = pack.0.join("shim/bin/.lake-real");
    program(
        &pack.0.join("tc/bin/lake"),
        r#"echo "Lake: $* $INNER $OTHER ${LAKE_PACK_LAKE-no} ${LAKE_USAGE_DECISIONS-no}""#,
    );
    std::os::unix::fs::symlink("pack", pack.0.join("current")).unwrap();
    let says = |args: &[&str], ends: &str| {
        let mut command = pack.lake(args);
        command.env("INNER", pack.0.join("current/lake")).env("OTHER", "/there/lake").env("ENDS", ends);
        // What Lake keeps is noted in this file for the build that it does itself, and for no other one.
        command.env("LAKE_USAGE_DECISIONS", "/there/decisions");
        said(output(&mut command)).1
    };
    let (lake, other) = (lake.display(), "/there/lake");
    let by_leanplug = format!("leanplug: {lake} {other}\nLake: env inside {lake} {other} no no\n");
    assert_eq!(says(&["build"], "0"), by_leanplug);
    assert_eq!(says(&["build"], "86"), format!("{by_leanplug}Lake: build {lake} {other} no /there/decisions\n"));
    assert_eq!(says(&["env", "printenv"], "0"), format!("Lake: env printenv {lake} {other} no /there/decisions\n"));
}

#[test]
fn a_build_that_was_killed_leaves_no_notes_of_the_one_before() {
    let pack = Pack::new("notes", "exit 0");
    let notes = pack.0.join("project/.lake/leanplug-last-build.txt");
    fs::create_dir_all(notes.parent().unwrap()).unwrap();
    fs::write(&notes, "of the build before").unwrap();
    assert_eq!(pack.says(&["env", "printenv"]).0, 0);
    assert!(notes.exists(), "no build, so the notes stay");
    assert_eq!(pack.says(&["build"]).0, 0);
    assert!(!notes.exists());
}

#[test]
fn a_pack_for_another_lake_gives_the_build_to_lake() {
    let pack = Pack::new("version", "echo leanplug");
    let version = |digest: &str| fs::write(pack.0.join("pack/VERSION"), format!("leanplug c for d and l {digest}\n"));
    version("0000").unwrap();
    for _ in 0..2 {
        assert_eq!(pack.says(&["build"]).1, pack.lakes("build"));
    }
    let digest = output(Command::new("sha256sum").arg(pack.0.join("tc/lib/lean/libLake_shared.so"))).stdout;
    version(String::from_utf8(digest).unwrap().split(' ').next().unwrap()).unwrap();
    for _ in 0..2 {
        assert_eq!(pack.says(&["build"]).1, "leanplug\n");
    }
    // Another toolchain at the same place, after the pack saw the first one.
    fs::write(pack.0.join("tc/lib/lean/libLake_shared.so"), "the other").unwrap();
    assert_eq!(pack.says(&["build"]).1, pack.lakes("build"));
}

#[test]
fn a_build_waits_for_lakes_lock_and_holds_it() {
    let pack = Pack::new("lock", "flock -n .lake/build.lock true && echo free || echo held");
    let held = pack.lock();
    held.lock().unwrap();
    let mut waits = start(pack.lake(&["build"]).stdout(Stdio::piped()).stderr(Stdio::piped()));
    std::thread::sleep(Duration::from_millis(300));
    assert!(waits.try_wait().unwrap().is_none(), "it did not wait");
    drop(held);
    let (code, out, err) = said(waits.wait_with_output().unwrap());
    assert_eq!((code, out.as_str()), (0, "held\n"));
    assert!(err.contains("waiting for another Lake process building this workspace to finish"), "{err}");
    let (_, out, _) = said(output(pack.lake(&["build"]).env("LAKE_NO_BUILD_LOCK", "1")));
    assert_eq!(out, "free\n");
}

#[test]
fn a_signal_ends_both_and_frees_the_lock() {
    for (signal, only_parent) in
        [(libc::SIGTERM, true), (libc::SIGINT, true), (libc::SIGINT, false), (libc::SIGKILL, true)]
    {
        let pack = Pack::new(&format!("signal-{signal}-{only_parent}"), "echo $$ > ../pid; exec sleep 300");
        let mut command = pack.lake(&["build"]);
        command.stdout(Stdio::null()).stderr(Stdio::null()).process_group(0);
        let mut runs = start(&mut command);
        let pid = || fs::read_to_string(pack.0.join("pid")).ok()?.trim().parse::<i32>().ok();
        until("the start of leanplug", || pid().is_some());
        let parent = runs.id().cast_signed();
        // SAFETY: the process is not waited for yet, so its number and that of its group are its own.
        unsafe { libc::kill(if only_parent { parent } else { -parent }, signal) };
        assert_eq!(runs.wait().unwrap().signal(), Some(signal));
        until("the end of leanplug", || pack.lock().try_lock().is_ok());
    }
}

#[test]
fn what_a_source_imports_is_brought_before_lake_runs() {
    let pack = Pack::new("env", r#"echo "$*" > ../brought; exit 0"#);
    fs::write(pack.0.join("project/Scratch.lean"), "import Look.A\n").unwrap();
    fs::create_dir_all(pack.0.join("home/.cache/leanplug")).unwrap();
    let args = ["env", "lean", "Scratch.lean"];
    assert_eq!(pack.says(&args), (0, pack.lakes("env lean Scratch.lean"), String::new()));
    assert!(!pack.0.join("brought").exists(), "without a service nothing can have stayed there");
    let mut command = pack.lake(&args);
    assert_eq!(said(output(command.env("LAKE_REMOTE_EXEC", "there:1"))).1, pack.lakes("env lean Scratch.lean"));
    let brought = fs::read_to_string(pack.0.join("brought")).unwrap();
    assert!(brought.starts_with("bring --store ") && brought.ends_with(" --root . Scratch.lean\n"), "{brought}");
    // What does not come is no reason to stop: Lean says what it misses.
    program(&pack.0.join("pack/leanplug"), "exit 2");
    let mut command = pack.lake(&args);
    let (code, out, err) = said(output(command.env("LAKE_REMOTE_EXEC", "there:1")));
    assert_eq!((code, out), (0, pack.lakes("env lean Scratch.lean")));
    assert!(!err.contains("error") && err.contains("import"), "{err}");
}
