//! A process of the work is killed in the middle of a call that changes something. The kernel never makes that call then, so what is there
//! is no doing of the work. What somebody else does there next is one more thing that the work sees, and the record has to say so.
//!
//! The recorder has such a call for some microseconds, and nobody else can tell when. So here it kills the process itself, once it has
//! noted the call and before it lets that go.

use crate::world::Call;
use crate::{Ask, Got, Settings, Way, mem, notify};
use libc::*;
use std::ffi::CString;
use std::fs;
use std::io::{BufRead, BufReader, Write};
use std::os::unix::fs::{PermissionsExt, symlink};
use std::path::Path;
use std::sync::atomic::{AtomicI32, AtomicUsize, Ordering::SeqCst};
use std::time::Duration;

const DOINGS: [&str; 8] = ["chmod", "unlink", "rename", "truncate", "write", "creat", "mkdir", "symlink"];
/// How many processes are killed in each of them.
const CALLS: usize = 12;

/// The process whose children are killed, and how many were.
static WORK: AtomicI32 = AtomicI32::new(0);
static KILLED: AtomicUsize = AtomicUsize::new(0);

/// Whether this one is gone before the recorder goes on. Every other one the recorder lets go just when it is killed.
fn is_gone_first(number: usize) -> bool {
    number.is_multiple_of(2)
}

/// Kills the process that made this call, if it is one of those.
pub fn kills(call: &Call) {
    let (work, ends) = (WORK.load(SeqCst), [SYS_exit, SYS_exit_group].contains(&c_long::from(call.nr)));
    if work == 0 || ends || mem::status(call.tid, "PPid") != Some(work) {
        return;
    }
    // Before the kill, since the work can say at once that this one is gone.
    let number = KILLED.fetch_add(1, SeqCst);
    unsafe { kill(call.tid, SIGKILL) };
    while is_gone_first(number) && !mem::is_dead(call.tid) {
        std::thread::sleep(Duration::from_micros(100));
    }
}

/// The work. For each directory it waits for a line and starts a process that does this there. Then it says that this one is gone, waits
/// until somebody else had a turn, and looks at what is there. In the last one of each kind nobody does anything.
fn works() -> ! {
    let waits = || std::io::stdin().read_line(&mut String::new()).unwrap();
    for what in DOINGS {
        for number in 0..=CALLS {
            let (path, other) = (format!("{what}{number}/f"), format!("{what}{number}/g"));
            let [at, to] = [&path, &other].map(|name| CString::new(name.as_str()).unwrap());
            waits();
            let made = if number < CALLS { unsafe { fork() } } else { -1 };
            if made == 0 {
                unsafe {
                    match what {
                        "chmod" => chmod(at.as_ptr(), 0o755),
                        "unlink" => unlink(at.as_ptr()),
                        "rename" => rename(at.as_ptr(), to.as_ptr()),
                        "truncate" => truncate(at.as_ptr(), 0),
                        "write" => open(at.as_ptr(), O_WRONLY | O_TRUNC),
                        "creat" => open(to.as_ptr(), O_WRONLY | O_CREAT, 0o644),
                        "mkdir" => mkdir(to.as_ptr(), 0o755),
                        _ => libc::symlink(c"f".as_ptr(), to.as_ptr()),
                    };
                    _exit(0)
                }
            }
            if made > 0 {
                unsafe { waitpid(made, std::ptr::null_mut(), 0) };
            }
            // The harness can have begun a line of its own.
            writeln!(std::io::stdout(), "\n{what}{number}").unwrap();
            waits();
            match what {
                "creat" | "mkdir" | "symlink" => drop(fs::symlink_metadata(&other)),
                _ => drop(fs::read(&path)),
            }
        }
    }
    std::process::exit(0)
}

/// Whether nobody has done this in this directory yet.
fn is_as_it_was(what: &str, dir: &Path) -> bool {
    let file = dir.join("f");
    match what {
        "chmod" => fs::metadata(&file).unwrap().permissions().mode() & 0o111 == 0,
        "creat" | "mkdir" | "symlink" => fs::symlink_metadata(dir.join("g")).is_err(),
        _ => fs::read(&file).is_ok_and(|text| text == b"old"),
    }
}

/// Somebody who is not of the work does it then.
fn does(what: &str, dir: &Path) {
    let (file, other) = (dir.join("f"), dir.join("g"));
    match what {
        "chmod" => fs::set_permissions(&file, fs::Permissions::from_mode(0o755)),
        "unlink" | "rename" => fs::remove_file(&file),
        "truncate" | "write" => fs::write(&file, "new"),
        "creat" => fs::write(&other, "new"),
        "mkdir" => fs::create_dir(&other),
        _ => symlink("f", &other),
    }
    .unwrap();
}

#[test]
fn what_a_process_was_to_change_that_was_killed_in_its_call_is_not_the_works_own() {
    let name = "killed::what_a_process_was_to_change_that_was_killed_in_its_call_is_not_the_works_own";
    if std::env::var_os("OBSERVER_KILLED").is_some() {
        works();
    }
    let root = std::env::temp_dir().join(format!("observer-killed-{}", std::process::id()));
    let mut wrong = Vec::new();
    for way in notify::works().then_some(Way::Notify).into_iter().chain([Way::Trace]) {
        for name in DOINGS.iter().flat_map(|what| (0..=CALLS).map(move |number| format!("{what}{number}"))) {
            fs::create_dir_all(root.join(&name)).unwrap();
            fs::write(root.join(name).join("f"), "old").unwrap();
        }
        let root = fs::canonicalize(&root).unwrap();
        let settings = Settings { root: root.clone(), way, ..Settings::default() };
        let program = std::env::current_exe().unwrap().into_os_string();
        let env = [("OBSERVER_KILLED".to_owned(), "1".into())];
        let mut watched =
            crate::start(&[program, "--exact".into(), name.into()], &root, &env, &settings, true).unwrap();
        let (mut to, from) = watched.pipes().unwrap();
        let mut lines = BufReader::new(from).lines().map(Result::unwrap);
        KILLED.store(0, SeqCst);
        WORK.store(watched.pid(), SeqCst);
        let mut never_made = Vec::new();
        for (at, what) in DOINGS.into_iter().enumerate() {
            for number in 0..=CALLS {
                let (name, killed) = (format!("{what}{number}"), at * CALLS + number);
                to.write_all(b"\n").unwrap();
                assert!(lines.any(|line| line == name), "{way:?}: the work ended before {name}");
                if number < CALLS {
                    assert_eq!(KILLED.load(SeqCst), killed + 1, "{way:?}, {name}: it was not killed in its call");
                    let is_never_made = is_as_it_was(what, &root.join(&name));
                    assert!(is_never_made || !is_gone_first(killed), "{way:?}, {name}: the kernel made it");
                    if is_never_made {
                        does(what, &root.join(&name));
                        never_made.push((what, number));
                    }
                }
                to.write_all(b"\n").unwrap();
            }
        }
        assert_eq!(watched.wait().unwrap(), 0);
        WORK.store(0, SeqCst);
        let seen = watched.whole(&[]);
        let got = |what: &str, number: usize| {
            let ask = match what {
                "creat" | "mkdir" | "symlink" => Ask::Link(format!("{what}{number}/g")),
                _ => Ask::File(format!("{what}{number}/f")),
            };
            let mut all = seen.asked.iter().chain(seen.shared.iter().flat_map(|(_, facts)| facts));
            all.find(|(one, _)| *one == ask).map(|(_, got)| got.clone())
        };
        let is_named = |what: &str, number: usize| {
            let names = ["f", "g"].map(|name| format!(" {what}{number}/{name}: "));
            seen.gaps.iter().any(|gap| names.iter().any(|name| gap.contains(name)))
        };
        let named = never_made.iter().filter(|(what, number)| is_named(what, *number)).count();
        println!("{way:?}: never made {}, named {named}", never_made.len());
        for (what, number) in never_made {
            let old: Got = got(what, CALLS).expect("it looks there");
            if !is_named(what, number) && got(what, number).is_none_or(|got| got == old) {
                wrong.push(format!("{way:?}, {what}{number}"));
            }
        }
        fs::remove_dir_all(root).unwrap();
    }
    assert!(wrong.is_empty(), "the record says nothing of these: {wrong:?}");
}
