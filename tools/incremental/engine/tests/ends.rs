//! How a plug-in is started, watched or not: it finds no terminal, what it writes to its errors comes through the engine as it would come
//! without it, and nothing of it is left when the engine is gone.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;

use common::*;
use std::fs::{self, File};
use std::io::Read;
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::os::unix::process::CommandExt;
use std::path::PathBuf;
use std::process::{Child, Command, Stdio};
use std::time::{Duration, Instant};

/// The engine that runs these units of the marked plug-in.
fn run(scratch: &Scratch, options: &[&str], units: &[&str]) -> Command {
    let mut engine = engine_program();
    engine.arg("run").arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path("")).args(options);
    engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(units);
    engine
}

/// What it says of its units, where it ends well.
fn says(mut engine: Command) -> String {
    let ran = engine.stdin(Stdio::null()).output().unwrap();
    assert!(ran.status.success(), "{}", String::from_utf8_lossy(&ran.stderr));
    String::from_utf8(ran.stdout).unwrap()
}

/// Waits until this is so, a minute at most.
fn until(what: &str, is_so: impl Fn() -> bool) {
    let begin = Instant::now();
    while !is_so() {
        assert!(begin.elapsed() < Duration::from_secs(60), "{what}");
        std::thread::sleep(Duration::from_millis(5));
    }
}

fn ends(engine: &mut Child) -> bool {
    let begin = Instant::now();
    while engine.try_wait().unwrap().is_none() {
        if begin.elapsed() > Duration::from_secs(60) {
            engine.kill().unwrap();
            engine.wait().unwrap();
            return false;
        }
        std::thread::sleep(Duration::from_millis(5));
    }
    true
}

/// A unit that writes the number of the plug-in and of each of its own processes, and goes on for ten minutes where `go` is not there:
/// one process that does what it is asked, one that ignores it, and two that left their parent and their session, of which one ignores
/// it too.
const LONG: &str = r#"long=shell:
[ -e go ] && { for pid in $(cat pids); do kill -0 $pid 2> /dev/null && echo beside $pid; done; echo done; exit; }
says='echo $$ >> pids; exec sleep 600'
echo $PPID >> pids
sh -c "$says" > /dev/null &
(trap '' INT TERM HUP; sh -c "$says" > /dev/null &)
setsid sh -c "sh -c '$says' > /dev/null & :"
(trap '' INT TERM HUP; setsid sh -c "sh -c '$says' > /dev/null & :")
sh -c "$says" > /dev/null
"#;

#[test]
fn nothing_of_a_run_outlives_the_engine_and_a_unit_that_it_ended_is_not_kept() {
    for options in [&[][..], &["--watch"]] {
        for signal in [libc::SIGKILL, libc::SIGINT, libc::SIGTERM] {
            let scratch = Scratch::new();
            let mut engine = run(&scratch, options, &[LONG]);
            let mut engine = engine.stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null()).spawn().unwrap();
            let pids = || -> Vec<i32> {
                let said = fs::read_to_string(scratch.path("pids")).unwrap_or_default();
                said.lines().filter_map(|line| line.parse().ok()).collect()
            };
            until("all of them are there", || pids().len() == 6);
            unsafe { libc::kill(engine.id().cast_signed(), signal) };
            engine.wait().unwrap();
            assert!(scratch.store().records("long").is_empty(), "{options:?}, signal {signal}");
            // The next one does not begin while anything of this one is there.
            scratch.write("go", "");
            let begin = Instant::now();
            let next = loop {
                let next = run(&scratch, options, &[LONG]).stdin(Stdio::null()).output().unwrap();
                let why = String::from_utf8(next.stderr).unwrap();
                if next.status.success()
                    || !why.contains("has not ended yet")
                    || begin.elapsed() > Duration::from_secs(60)
                {
                    break String::from_utf8(next.stdout).unwrap() + &why;
                }
            };
            println!("{options:?}, signal {signal}: the next one has ended after {:?}", begin.elapsed());
            let left: Vec<i32> = pids().into_iter().filter(|pid| unsafe { libc::kill(*pid, 0) } == 0).collect();
            left.iter().for_each(|pid| _ = unsafe { libc::kill(*pid, libc::SIGKILL) });
            assert_eq!(left, Vec::<i32>::new(), "{options:?}, signal {signal}");
            assert!(next.starts_with("ran "), "{options:?}, signal {signal}: {next}");
            let kept = format!("{:?}", scratch.store().records("long")[0]);
            assert!(!kept.contains("beside"), "{options:?}, signal {signal}: {kept}");
        }
    }
}

/// The parent of the plug-in is the process that ends all that it started. A unit can kill that one too, and then nobody ends the rest.
#[test]
fn a_unit_that_kills_the_process_above_the_plug_in_fails_the_run_that_says_why_and_is_not_kept() {
    for options in [&[][..], &["--watch"]] {
        let scratch = Scratch::new();
        let kills = "bad=shell:[ -e go ] && { echo done; exit; }; \
             read -r pid name state above rest < /proc/$PPID/stat; echo $pid > plug-in; kill -9 $above; sleep 600";
        let units = ["good=shell:echo good", kills];
        let ran = run(&scratch, options, &units).stdin(Stdio::null()).output().unwrap();
        let why = String::from_utf8(ran.stderr).unwrap();
        assert!(!ran.status.success(), "{options:?}: {why}");
        let line =
            "it ended before it had answered: the process that watches over this one was killed, by it or from outside";
        assert!(why.contains(line), "{options:?}: {why}");
        assert!(scratch.store().records("bad").is_empty(), "{options:?}");
        let plug_in = fs::read_to_string(scratch.path("plug-in")).unwrap();
        let state = || fs::read_to_string(format!("/proc/{}/stat", plug_in.trim())).unwrap_or_default();
        until("the plug-in has ended", || state().is_empty() || state().contains(") Z "));
        scratch.write("go", "");
        let next = says(run(&scratch, options, &units));
        assert!(next.lines().any(|line| line.starts_with("ran ") && line.contains("bad")), "{options:?}: {next}");
        assert_eq!(scratch.store().records("bad").len(), 1, "{options:?}");
    }
}

/// All below these directories: each path, when it was changed, and what is in it.
fn all_of(dirs: [PathBuf; 2]) -> Vec<(PathBuf, (i64, i64), Vec<u8>)> {
    let (mut all, mut dirs) = (Vec::new(), dirs.to_vec());
    while let Some(dir) = dirs.pop() {
        all.push((dir.clone(), time(&dir), Vec::new()));
        for entry in fs::read_dir(dir).unwrap() {
            let path = entry.unwrap().path();
            if path.is_dir() {
                dirs.push(path)
            } else {
                all.push((path.clone(), time(&path), fs::read(&path).unwrap()))
            }
        }
    }
    all.sort();
    all
}

/// The process that ends all is stopped, as if it got no processor for so long.
#[test]
fn where_what_a_killed_engine_left_takes_longer_the_next_one_is_refused_and_does_nothing() {
    for options in [&[][..], &["--watch"]] {
        let scratch = Scratch::new();
        let unit = "long=shell:echo $PPID > pid; echo x >> began; [ -e go ] || sleep 600; echo done";
        let mut engine = run(&scratch, options, &[unit]);
        let mut engine = engine.stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null()).spawn().unwrap();
        until("the unit runs", || fs::read_to_string(scratch.path("began")).is_ok_and(|text| text == "x\n"));
        let plug_in = scratch.read("pid");
        let of_it = fs::read_to_string(format!("/proc/{}/stat", plug_in.trim())).unwrap();
        let keeper: i32 = of_it.rsplit_once(')').unwrap().1.split_whitespace().nth(1).unwrap().parse().unwrap();
        assert_ne!(keeper, engine.id().cast_signed(), "somebody is between them");
        unsafe { libc::kill(keeper, libc::SIGSTOP) };
        scratch.write("go", "");
        engine.kill().unwrap();
        engine.wait().unwrap();
        let before = all_of([scratch.path(""), scratch.store_dir()]);
        let begin = Instant::now();
        let refused = run(&scratch, options, &[unit]).stdin(Stdio::null()).output().unwrap();
        println!("{options:?}: refused after {:?}", begin.elapsed());
        let after = all_of([scratch.path(""), scratch.store_dir()]);
        unsafe { libc::kill(keeper, libc::SIGCONT) };
        let why = String::from_utf8(refused.stderr).unwrap();
        assert!(!refused.status.success() && why.contains("has not ended yet"), "{options:?}: {why}");
        assert_eq!(String::from_utf8(refused.stdout).unwrap(), "", "{options:?}");
        assert_eq!(before, after, "{options:?}: it wrote something");
        until("it is gone", || unsafe { libc::kill(keeper, 0) } != 0);
        assert!(says(run(&scratch, options, &[unit])).starts_with("ran "));
        assert_eq!(scratch.read("began"), "x\nx\n", "the refused one started nothing");
    }
}

/// The unit waits until somebody has read its first line, so that comes while it runs. And what a unit wrote stands before what the
/// engine says of it, where both go to one place.
#[test]
fn what_a_plug_in_writes_to_its_errors_comes_at_once_and_before_what_the_engine_says_next() {
    let unit = |name: &str| {
        let to = "/proc/$PPID/fd/2";
        format!(
            "{name}=shell:echo {name} begins >> {to}; until [ -e {name}.txt ]; do sleep 0.01; done; echo {name} ends >> {to}"
        )
    };
    let units = ["a", "b", "c"].map(unit);
    let units: Vec<&str> = units.iter().map(String::as_str).collect();
    for options in [&["--jobs", "1"][..], &["--jobs", "1", "--watch"], &["--jobs", "1", "--terminal"]] {
        let scratch = Scratch::new();
        let log = scratch.path("").parent().unwrap().join("log");
        let to = File::options().create(true).append(true).open(&log).unwrap();
        let mut engine = run(&scratch, options, &units);
        let mut engine = engine.stdin(Stdio::null()).stdout(to.try_clone().unwrap()).stderr(to).spawn().unwrap();
        let said = || fs::read_to_string(&log).unwrap();
        for name in ["a", "b", "c"] {
            until("the first line comes while the unit runs", || said().contains(&format!("{name} begins\n")));
            assert!(!said().contains(&format!("{name} ends")));
            scratch.write(&format!("{name}.txt"), "");
        }
        assert!(ends(&mut engine), "it does not end");
        let said = said();
        let at = |what: String| said.find(&what).unwrap_or_else(|| panic!("{what} is not in {said}"));
        for name in ["a", "b", "c"] {
            assert!(at(format!("{name} ends\n")) < at(format!(" {name}: ")), "{options:?}: {said}");
        }
        fs::remove_file(&log).unwrap();
    }
}

/// Somebody takes both slowly from one pipe. So much of what the unit wrote is still on its way when the engine hears that it has ended.
#[test]
fn what_a_unit_wrote_stands_before_what_the_engine_says_of_it_also_where_somebody_takes_it_slowly() {
    for options in [&[][..], &["--watch"], &["--terminal"]] {
        let scratch = Scratch::new();
        let unit = "much=shell:exec 3>> /proc/$PPID/fd/2; seq 40000 >&3; echo the last >&3; echo done";
        let (mut from, to) = std::io::pipe().unwrap();
        // The command has the pipe open too, for as long as it is there.
        let mut engine = {
            let mut engine = run(&scratch, options, &[unit]);
            engine.stdin(Stdio::null()).stdout(to.try_clone().unwrap()).stderr(to).spawn().unwrap()
        };
        let (mut said, mut piece) = (Vec::new(), [0; 4096]);
        while let many @ 1.. = from.read(&mut piece).unwrap() {
            said.extend_from_slice(&piece[..many]);
            std::thread::sleep(Duration::from_millis(1));
        }
        assert!(engine.wait().unwrap().success());
        let said = String::from_utf8(said).unwrap();
        let (last, of_it) = (said.find("the last\n").unwrap(), said.find(" much: ").unwrap());
        assert!(last < of_it, "{options:?}: {} bytes came behind it", last - of_it);
    }
}

/// Else a plug-in that writes much would wait for good once the pipe of the engine is full.
#[test]
fn a_run_whose_errors_nobody_takes_comes_to_its_end() {
    for options in [&[][..], &["--watch"]] {
        let scratch = Scratch::new();
        let unit = "much=shell:exec 3>> /proc/$PPID/fd/2; yes much | head -c 20000000 >&3; echo done";
        let mut engine = run(&scratch, options, &[unit]);
        let mut engine = engine.stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::piped()).spawn().unwrap();
        let mut errors = engine.stderr.take().unwrap();
        errors.read_exact(&mut [0; 5]).unwrap();
        drop(errors);
        assert!(ends(&mut engine), "{options:?}: it does not end");
    }
}

/// The same where somebody takes all of it: no byte is lost.
#[test]
fn all_that_a_plug_in_writes_to_its_errors_arrives() {
    let scratch = Scratch::new();
    let unit = "much=shell:exec 3>> /proc/$PPID/fd/2; seq 1000000 >&3; echo done";
    let ran = run(&scratch, &[], &[unit]).stdin(Stdio::null()).output().unwrap();
    let came = String::from_utf8(ran.stderr).unwrap();
    assert!(ran.status.success());
    assert!(came.lines().map(|line| line.parse::<i32>().unwrap()).eq(1..=1_000_000), "{} bytes", came.len());
}

/// The engine as somebody starts it at a prompt, whose session has a terminal, or as a job starts it, where there is none.
fn at_a_terminal(mut engine: Command, has: bool) -> Command {
    let (mut ours, mut its) = (0, 0);
    let none = std::ptr::null_mut();
    assert_eq!(unsafe { libc::openpty(&raw mut ours, &raw mut its, none, none.cast(), none.cast()) }, 0);
    let both = unsafe { [OwnedFd::from_raw_fd(ours), OwnedFd::from_raw_fd(its)] };
    let own = move || {
        let at = both[1].as_raw_fd();
        let is_done = unsafe { libc::setsid() >= 0 && (!has || libc::ioctl(at, libc::TIOCSCTTY, 0) == 0) };
        if is_done { Ok(()) } else { Err(std::io::Error::last_os_error()) }
    };
    unsafe { engine.pre_exec(own) };
    engine
}

#[test]
fn a_plug_in_finds_no_terminal_but_where_it_is_to_have_one_and_then_its_units_hang_on_it() {
    let unit = "asks=shell:( : > /dev/tty ) 2> /dev/null && echo opens; echo asked";
    let ran = |scratch: &Scratch, options: &[&str], has| {
        let said = says(at_a_terminal(run(scratch, options, &[unit]), has));
        (said.starts_with("ran "), format!("{:?}", scratch.store().records("asks")[0]).contains("opens"))
    };
    let scratch = Scratch::new();
    assert_eq!(ran(&scratch, &["--watch"], true), (true, false), "there is one, and it finds none");
    assert_eq!(ran(&scratch, &["--watch"], false), (false, false), "so it is the same where there is none");
    assert_eq!(ran(&scratch, &["--watch"], true), (false, false), "and the same again at a prompt");
    assert_eq!(ran(&scratch, &["--watch", "--terminal"], false), (false, false), "it would find none here either");
    assert_eq!(ran(&scratch, &["--watch", "--terminal"], true), (true, true), "here it would find one");
    assert_eq!(ran(&scratch, &["--watch", "--terminal"], true), (false, true), "and one again");
}
