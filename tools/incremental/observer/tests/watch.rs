//! That the recorder sees what a process used, and says so when it cannot.

mod common;

use common::{Scratch, all, asked, files, run, settings};
use observer::{Ask, Got, Settings, Way, answer};

#[test]
fn a_file_that_was_read_is_in_the_record() {
    let scratch = Scratch::new("read");
    scratch.write("in.txt", "one\n");
    let mut settings = settings(&scratch.at);
    settings.results = vec![scratch.at.join("out.txt")];
    let (ended, seen) = run(&scratch.at, &settings, "cat in.txt > out.txt");
    assert_eq!(ended, 0, "{:?}", seen.gaps);
    let facts = all(&seen);
    let digest = answer::digest(b"one\n");
    assert_eq!(asked(&facts, &Ask::File("in.txt".to_owned())), Some(Got::Found(digest)));
    // What the work made itself is no input.
    assert!(!files(&facts).contains(&"out.txt".to_owned()), "{:?}", files(&facts));
}

#[test]
fn a_file_that_is_not_there_is_in_the_record() {
    let scratch = Scratch::new("absent");
    let settings = settings(&scratch.at);
    let (_, seen) = run(&scratch.at, &settings, "cat gone.txt 2>/dev/null; true");
    assert_eq!(asked(&all(&seen), &Ask::File("gone.txt".to_owned())), Some(Got::Absent));
}

#[test]
fn a_file_that_may_not_be_read_is_not_absent() {
    let scratch = Scratch::new("refused");
    let at = scratch.write("secret.txt", "shh\n");
    let mut mode = std::fs::metadata(&at).expect("the file").permissions();
    std::os::unix::fs::PermissionsExt::set_mode(&mut mode, 0o000);
    std::fs::set_permissions(&at, mode).expect("the mode");
    let settings = settings(&scratch.at);
    let (_, seen) = run(&scratch.at, &settings, "cat secret.txt 2>/dev/null; true");
    let got = asked(&all(&seen), &Ask::File("secret.txt".to_owned()));
    let refused = Got::Found(answer::REFUSED.to_owned());
    // Only where the test does not run as the owner of everything.
    if unsafe { libc::geteuid() } != 0 {
        assert_eq!(got, Some(refused), "a file that is there and refused is not absent");
    }
}

#[test]
fn a_link_is_asked_for_as_a_link() {
    let scratch = Scratch::new("link");
    scratch.write("to.txt", "there\n");
    std::os::unix::fs::symlink("to.txt", scratch.at.join("from.txt")).expect("the link");
    let settings = settings(&scratch.at);
    let (_, seen) = run(&scratch.at, &settings, "readlink from.txt > /dev/null");
    let got = asked(&all(&seen), &Ask::Link("from.txt".to_owned()));
    assert_eq!(got, Some(Got::Found("link to.txt".to_owned())));
}

#[test]
fn the_names_of_a_directory_are_one_question() {
    let scratch = Scratch::new("names");
    scratch.write("here/one.txt", "1\n");
    scratch.write("here/two.txt", "2\n");
    let settings = settings(&scratch.at);
    let (_, seen) = run(&scratch.at, &settings, "ls here > /dev/null");
    let facts = all(&seen);
    let listed = facts.iter().find(|(ask, _)| matches!(ask, Ask::Dir(path, _) if path == "here"));
    assert!(listed.is_some(), "the listing is not in {:?}", facts.iter().map(|(ask, _)| ask).collect::<Vec<_>>());
}

#[test]
fn a_variable_counts_only_where_it_was_given() {
    let scratch = Scratch::new("variable");
    let mut settings = settings(&scratch.at);
    settings.variables = vec!["PATH".to_owned()];
    let (_, seen) = run(&scratch.at, &settings, "true");
    let facts = all(&seen);
    assert!(asked(&facts, &Ask::Variable("PATH".to_owned())).is_some());
    assert!(seen.gaps.iter().all(|gap| !gap.starts_with("variable:")), "{:?}", seen.gaps);
}

#[test]
fn a_variable_that_nobody_named_is_a_gap() {
    let scratch = Scratch::new("undeclared");
    let settings = settings(&scratch.at);
    let (_, seen) = run(&scratch.at, &settings, "true");
    assert!(seen.gaps.iter().any(|gap| gap.starts_with("variable: PATH")), "{:?}", seen.gaps);
}

#[test]
fn an_accepted_gap_is_named_and_does_not_make_the_record_incomplete() {
    let scratch = Scratch::new("accepted");
    let mut settings = settings(&scratch.at);
    settings.accepted = vec!["variable".to_owned()];
    let (_, seen) = run(&scratch.at, &settings, "true");
    assert!(seen.gaps.is_empty(), "{:?}", seen.gaps);
    assert!(seen.accepted.iter().any(|gap| gap.starts_with("variable: PATH")), "{:?}", seen.accepted);
}

#[test]
fn only_a_result_that_the_work_wrote_itself_is_no_input() {
    let scratch = Scratch::new("results");
    scratch.write("out/old.txt", "old\n");
    let mut settings = settings(&scratch.at);
    settings.results = vec![scratch.at.join("out")];
    let (ended, seen) = run(&scratch.at, &settings, "cat out/old.txt > out/new.txt");
    assert_eq!(ended, 0);
    let read = files(&all(&seen));
    assert!(!read.contains(&"out/new.txt".to_owned()), "{read:?}");
    assert!(read.contains(&"out/old.txt".to_owned()), "somebody else made it, so it is an input: {read:?}");
}

#[test]
fn a_file_that_was_looked_for_and_then_made_stays_a_question() {
    let scratch = Scratch::new("cache");
    let settings = settings(&scratch.at);
    let (_, seen) = run(&scratch.at, &settings, "test -e cache.txt || echo made > cache.txt");
    assert_eq!(asked(&all(&seen), &Ask::File("cache.txt".to_owned())), Some(Got::Absent));
}

#[test]
fn a_question_for_a_strange_process_is_a_gap() {
    let scratch = Scratch::new("kill");
    let settings = settings(&scratch.at);
    let strange = std::os::unix::process::parent_id();
    let (_, seen) = run(&scratch.at, &settings, &format!("kill -0 {strange}; true"));
    assert!(seen.gaps.iter().any(|gap| gap.starts_with("process: it asks for a process")), "{:?}", seen.gaps);
    let (_, seen) = run(&scratch.at, &settings, "sleep 5 & kill $!; true");
    assert!(!seen.gaps.iter().any(|gap| gap.starts_with("process: it asks")), "{:?}", seen.gaps);
}

#[test]
fn a_fact_of_the_machine_is_a_question() {
    let scratch = Scratch::new("host");
    let settings = settings(&scratch.at);
    let (_, seen) = run(&scratch.at, &settings, "uname -a > /dev/null");
    let facts = all(&seen);
    assert_eq!(asked(&facts, &Ask::Host("uname".to_owned())), Some(answer::host("uname")));
    assert_eq!(asked(&facts, &Ask::Host("identity".to_owned())), Some(answer::host("identity")));
}

#[test]
fn the_free_space_of_a_file_system_is_a_gap_and_no_question() {
    let scratch = Scratch::new("space");
    let settings = settings(&scratch.at);
    let (_, seen) = run(&scratch.at, &settings, "df . > /dev/null 2>&1; true");
    let names: Vec<&Ask> = all(&seen).iter().map(|(ask, _)| ask).cloned().collect::<Vec<_>>().leak().iter().collect();
    assert!(!names.iter().any(|ask| matches!(ask, Ask::Host(what) if what.starts_with("space"))));
    assert!(seen.gaps.iter().any(|gap| gap.contains("how much space is free")), "{:?}", seen.gaps);
}

#[test]
fn a_program_that_was_run_is_in_the_record_with_its_loader() {
    let scratch = Scratch::new("program");
    let settings = settings(&scratch.at);
    let (_, seen) = run(&scratch.at, &settings, "/bin/echo hello > /dev/null");
    let read = files(&all(&seen));
    assert!(read.iter().any(|path| path.ends_with("/bin/echo") || path.ends_with("/echo")), "{read:?}");
    assert!(read.iter().any(|path| path.contains("ld-") || path.contains("libc")), "{read:?}");
}

#[test]
fn a_record_without_the_watching_is_never_whole() {
    let scratch = Scratch::new("unwatched");
    scratch.write("in.txt", "one\n");
    let mut settings = Settings { way: Way::None, ..settings(&scratch.at) };
    settings.variables = vec!["PATH".to_owned()];
    let (ended, seen) = run(&scratch.at, &settings, "cat in.txt > /dev/null");
    assert_eq!(ended, 0);
    assert!(all(&seen).iter().all(|(ask, _)| !matches!(ask, Ask::File(path) if path == "in.txt")));
}

/// The kernel makes some limits from the size of the machine, so on another one a record that holds them never fits.
#[test]
fn a_limit_that_only_a_larger_machine_has_counts_for_work_that_asked_for_it_and_for_no_other() {
    let scratch = Scratch::new("one-limit");
    let settings = settings(&scratch.at);
    let nproc = Ask::Host("limit nproc".to_owned());
    let mut limit = libc::rlimit { rlim_cur: 0, rlim_max: 0 };
    assert_eq!(unsafe { libc::getrlimit(libc::RLIMIT_NPROC, &raw mut limit) }, 0);
    let set = |cur| {
        let one = libc::rlimit { rlim_cur: cur, ..limit };
        assert_eq!(unsafe { libc::setrlimit(libc::RLIMIT_NPROC, &raw const one) }, 0);
    };
    let asking = format!("{} born-with prlimit64 > /dev/null", env!("CARGO_BIN_EXE_odd"));
    for (line, asks) in [("true", false), (asking.as_str(), true)] {
        set(limit.rlim_cur);
        let (_, seen) = run(&scratch.at, &settings, line);
        let facts = all(&seen);
        let hosts = facts.iter().filter(|(ask, _)| matches!(ask, Ask::Host(_)));
        let hosts: Vec<_> = hosts.cloned().collect();
        assert!(hosts.iter().all(|(ask, got)| answer::now(ask) == *got), "{line}: {hosts:?}");
        // The next machine is a smaller one.
        set(limit.rlim_cur - 1);
        let others: Vec<_> = hosts.iter().filter(|(ask, got)| answer::now(ask) != *got).map(|(ask, _)| ask).collect();
        assert_eq!(others, if asks { vec![&nproc] } else { vec![] }, "{line}");
        // The kernel holds each process to these, also one that never asks.
        for name in ["cpu", "fsize", "data", "stack", "core", "nofile", "memlock", "as", "rttime"] {
            assert!(asked(&facts, &Ask::Host(format!("limit {name}"))).is_some(), "{line}: {name}");
        }
    }
    set(limit.rlim_cur);
}

#[test]
fn a_fact_of_the_machine_that_the_client_accepts_is_named_and_not_asked() {
    let scratch = Scratch::new("accepted-fact");
    let mut settings = settings(&scratch.at);
    settings.accepted = vec!["host: uname".to_owned()];
    let (_, seen) = run(&scratch.at, &settings, "uname > /dev/null");
    let facts = all(&seen);
    assert_eq!(asked(&facts, &Ask::Host("uname".to_owned())), None);
    assert!(asked(&facts, &Ask::Host("limit nofile".to_owned())).is_some(), "only what it named is accepted");
    assert!(seen.accepted.contains("host: uname"), "{:?}", seen.accepted);
}

#[test]
fn a_digest_that_the_client_has_is_used_and_the_file_is_not_read() {
    let scratch = Scratch::new("known");
    let at = scratch.write("in.txt", "one");
    // Older than one tick of the clock, so that the stamp says whether it changed.
    std::thread::sleep(std::time::Duration::from_millis(50));
    let there = answer::stat(std::os::unix::ffi::OsStrExt::as_bytes(at.as_os_str()), true).expect("the file");
    let mut settings = settings(&scratch.at);
    // A wrong one, which only the client can have given.
    settings.known = std::sync::Arc::new([(answer::stamp(&there), "given".to_owned())].into());
    let (_, seen) = run(&scratch.at, &settings, "cat in.txt > /dev/null");
    assert_eq!(asked(&all(&seen), &Ask::File("in.txt".to_owned())), Some(Got::Found("given".to_owned())));
    // With another stamp it is another file.
    std::thread::sleep(std::time::Duration::from_millis(20));
    scratch.write("in.txt", "one");
    let (_, seen) = run(&scratch.at, &settings, "cat in.txt > /dev/null");
    assert_eq!(asked(&all(&seen), &Ask::File("in.txt".to_owned())), Some(Got::Found(answer::digest(b"one"))));
}

/// In a process whose handler has no `SA_RESTART`, a signal can end a call that the recorder never took. The program goes
/// another way then than it goes when nobody watches, so the record has to say it.
#[test]
fn a_call_that_a_signal_ended_is_always_named() {
    let scratch = Scratch::new("lost");
    let mut settings = settings(&scratch.at);
    settings.variables = vec!["PATH".to_owned()];
    settings.accepted = vec!["process".to_owned()];
    let lose = |signal: &str, again: &str, shape: &str| {
        // The shell has a handler of its own, so it does not stay.
        let line = format!("exec {} lose {signal} {again} '{shape}' said", env!("CARGO_BIN_EXE_odd"));
        drop(std::fs::remove_file(scratch.at.join("said")));
        let (_, seen) = run(&scratch.at, &settings, &line);
        let ended = std::fs::read_to_string(scratch.at.join("said")).expect("the program says how it went");
        let gap = seen.gaps.iter().find(|gap| gap.starts_with("signal: one ended a call"));
        let times =
            |gap: &String| gap.rsplit_once('(').map_or(1, |(_, times)| times.replace(" times)", "").parse().unwrap());
        let is_question = files(&all(&seen)).iter().any(|path| ended.lines().any(|look| path.contains(look)));
        (ended.lines().count(), gap.map_or(0, times), is_question)
    };
    for signal in ["usr1", "term", "int", "hup", "winch", "rt"] {
        assert_eq!(lose(signal, "again", ""), (0, 0, false), "{signal}: the kernel makes the call again");
        for shape in ["", "orphan", "last"] {
            // Linux had a fault (repaired by cce436aafc2) by which a signal can end a call that the recorder took and answered.
            // The look is a question of the record then, and no recorder can see it.
            let tries = std::iter::repeat_with(|| lose(signal, "no", shape)).take(5);
            let (ended, named, _) = { tries }.find(|(_, _, is_question)| !is_question).expect("a call was lost");
            assert_eq!(ended > 0, observer::can_notify(), "{signal}, {shape}");
            assert_eq!(named, ended, "{signal}, {shape}: each one is named");
        }
    }
}
