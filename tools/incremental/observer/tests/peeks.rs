//! A machine that lets nobody read the memory of a process that is not stopped, as the workers of a build service can. The recorder
//! then traces the work and peeks at its memory. Whether it has to is asked once in a process, so the tests here start this program
//! again under such a filter.

mod common;

use common::Scratch;
use observer::{Settings, Way};
use std::collections::BTreeSet;
use std::ffi::OsString;
use std::os::unix::process::CommandExt;

/// Refuses the calls `process_vm_readv` and `seccomp` to this process and to all that it starts.
fn refuse() -> std::io::Result<()> {
    use libc::{BPF_ABS, BPF_JEQ, BPF_JMP, BPF_K, BPF_LD, BPF_RET, BPF_W, sock_filter};
    let one = |code: u32, jt, jf, k| sock_filter { code: code as u16, jt, jf, k };
    let mut lines = [
        one(BPF_LD | BPF_W | BPF_ABS, 0, 0, 0),
        one(BPF_JMP | BPF_JEQ | BPF_K, 1, 0, libc::SYS_process_vm_readv as u32),
        one(BPF_JMP | BPF_JEQ | BPF_K, 0, 1, libc::SYS_seccomp as u32),
        one(BPF_RET | BPF_K, 0, 0, libc::SECCOMP_RET_ERRNO | libc::EPERM as u32),
        one(BPF_RET | BPF_K, 0, 0, libc::SECCOMP_RET_ALLOW),
    ];
    let program = libc::sock_fprog { len: lines.len() as u16, filter: lines.as_mut_ptr() };
    let mode = libc::SECCOMP_MODE_FILTER;
    let is_set = unsafe {
        libc::prctl(libc::PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) == 0
            && libc::prctl(libc::PR_SET_SECCOMP, mode, &raw const program) == 0
    };
    if is_set { Ok(()) } else { Err(std::io::Error::last_os_error()) }
}

/// Every question of a run with its answer, and each gap, for work with short paths, long ones, variables, sockets and programs that
/// it starts.
fn records(way: Way) -> std::io::Result<BTreeSet<String>> {
    let mut all = BTreeSet::new();
    let scratch = Scratch::new("peeks");
    let mut deep = scratch.at.join("deep");
    // The kernel takes a path of at most 4,095 bytes.
    while deep.as_os_str().len() < 4_095 - 202 {
        deep.push("d".repeat(200));
    }
    std::fs::create_dir_all(&deep)?;
    deep.push("f".repeat(4_095 - 1 - deep.as_os_str().len()));
    assert_eq!(deep.as_os_str().len(), 4_095);
    std::fs::write(&deep, "far\n")?;
    scratch.write("a.txt", "a\n");
    let far = format!("read x < {}; [ \"$x\" = far ]", deep.display());
    let longer = format!("read x < {}x || true", deep.display());
    let many = "for i in 1 2 3 4 5 6 7 8; do WORD=$i /bin/cat a.txt b-$i /dev/null || true; done 2>&1 | wc -l";
    // It closes its memory to all others and reads the file then.
    let closed = format!("{} closed a.txt", env!("CARGO_BIN_EXE_odd"));
    for line in ["read x < a.txt", &far, &longer, "cd deep && ls . > /dev/null && cat ../a.txt", many, &closed] {
        let settings = Settings {
            root: scratch.at.clone(),
            way,
            variables: vec!["PATH".to_owned()],
            ..common::settings(&scratch.at)
        };
        let env = [("PATH".to_owned(), OsString::from("/usr/bin:/bin"))];
        let line = ["/bin/sh", "-c", line].map(OsString::from);
        let mut watched = observer::start(&line, &scratch.at, &env, &settings, false)?;
        assert_eq!(watched.wait()?, 0, "{line:?}");
        let seen = watched.whole(&[]);
        let facts = common::all(&seen).iter().map(|fact| format!("{fact:?}")).collect::<Vec<_>>();
        assert!(!facts.is_empty());
        all.extend(facts.into_iter().chain(seen.gaps).map(|one| one.replace(&*scratch.at.to_string_lossy(), "ROOT")));
    }
    Ok(all)
}

/// The records that this program says when it is started again, with the filter or without it. Nothing else differs.
fn said(is_refused: bool) -> BTreeSet<String> {
    let mut again = std::process::Command::new(std::env::current_exe().unwrap());
    let name = if is_refused { "says_its_records_under_the_filter" } else { "says_its_records" };
    again.args(["--ignored", "--exact", name, "--nocapture"]);
    let done = unsafe { again.pre_exec(move || if is_refused { refuse() } else { Ok(()) }) }.output().unwrap();
    let text = String::from_utf8_lossy(&done.stdout);
    assert!(done.status.success(), "{text}{}", String::from_utf8_lossy(&done.stderr));
    text.lines().filter_map(|line| line.strip_prefix("RECORD ")).map(str::to_owned).collect()
}

fn say(way: Way) {
    for one in records(way).unwrap() {
        println!("\nRECORD {}", one.escape_debug());
    }
}

#[test]
fn a_record_has_the_same_questions_where_the_recorder_has_to_peek() {
    let (peeked, traced) = (said(true), said(false));
    assert!(peeked.iter().any(|one| one.contains("b-8")), "{peeked:#?}");
    let only = |one: &BTreeSet<String>, other: &BTreeSet<String>| one.difference(other).cloned().collect::<Vec<_>>();
    let (peek, copy) = (only(&peeked, &traced), only(&traced, &peeked));
    assert!(peek.is_empty() && copy.is_empty(), "only with peeks: {peek:#?}, only without: {copy:#?}");
}

#[test]
#[ignore = "the test above starts it"]
fn says_its_records() {
    say(Way::Trace);
}

#[test]
#[ignore = "the test above starts it under a filter"]
fn says_its_records_under_the_filter() {
    assert!(!observer::can_notify());
    let error = records(Way::Notify).unwrap_err().to_string();
    assert!(error.contains("process_vm_readv is refused here"), "{error}");
    say(Way::Either);
}
