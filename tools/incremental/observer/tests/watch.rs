//! That the recorder sees what a process used, and says so when it cannot.

mod common;

use common::{Scratch, all, asked, files, run, settings};
use observer::{Ask, Got, Settings, Way, answer};
use std::collections::BTreeMap;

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
    // Only where the test does not run as the owner of everything.
    if unsafe { libc::geteuid() } != 0 {
        let is_there = matches!(&got, Some(Got::Found(what)) if what.starts_with("not readable: file "));
        assert!(is_there, "a file that is there and refused is not absent, and nobody is kept from it: {got:?}");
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

/// By `stat` and by `lstat`. Each link on the way is a question, also on the way to a file or to nothing: another file can be there once
/// it leads elsewhere, and the unit can have been the one that made it.
#[test]
fn a_look_at_a_directory_says_which_one_it_is() {
    let scratch = Scratch::new("which");
    let file = scratch.write("deep/one/in/f", "text\n");
    std::os::unix::fs::symlink("one", scratch.at.join("deep/now")).expect("the link");
    let settings = settings(&scratch.at);
    let links = |command: &str| {
        let (ended, seen) = run(&scratch.at, &settings, command);
        assert_eq!(ended, 0, "{command}: {:?}", seen.gaps);
        let of_it = |(ask, got): (Ask, Got)| match ask {
            Ask::Link(path) if path.starts_with("deep") || file.starts_with(&path) => Some((path, got)),
            _ => None,
        };
        all(&seen).into_iter().filter_map(of_it).collect::<BTreeMap<_, _>>()
    };
    let is = |path: &str, what: &str| (path.to_owned(), Got::Found(what.to_owned()));
    // The way the work named, and the way it leads to: a question for each, since either of them can change alone.
    let way = [
        is("deep", "directory"),
        is("deep/now", "link one"),
        is("deep/now/in", "directory"),
        is("deep/one", "directory"),
        is("deep/one/in", "directory"),
    ];
    for command in ["test -d deep/now/in", "stat deep/now/in > /dev/null", "test -d \"$PWD/deep/now/in\""] {
        assert_eq!(links(command), BTreeMap::from(way.clone()), "{command}");
    }
    // A file has a question for its content, and so none for the directories on its way.
    assert_eq!(links("test -f deep/now/in/f"), BTreeMap::from([is("deep/now", "link one")]));
}

/// `/proc/self` leads to a number, and that is another one in each process. So where a link of `/proc` leads is no question: it would
/// have another answer each time. A link of the project is one, and what a descriptor leads to has a question by its own name.
#[test]
fn where_a_process_finds_itself_is_no_question() {
    let scratch = Scratch::new("itself");
    let _ = scratch.write("one/f", "text\n");
    let _ = scratch.write("two/f", "text\n");
    for (to, at) in [("one", "now"), ("/proc/self/fd", "open"), ("/proc/self/cgroup", "group"), ("/dev/fd", "dev")] {
        std::os::unix::fs::symlink(to, scratch.at.join(at)).expect("the link");
    }
    let settings = settings(&scratch.at);
    // Once a work has changed something, the links on the way of its looks are questions.
    let asks = |command: &str| {
        let _ = std::fs::remove_file(scratch.at.join("made"));
        let (_, seen) = run(&scratch.at, &settings, &format!("echo mine > made; {command}"));
        let mut facts = all(&seen);
        // Where a link of the project leads into `/proc/self`, that is a gap. The question beside it has the answer of this process,
        // whose descriptors are other ones each time.
        let is_own = |ask: &Ask| matches!(ask, Ask::File(path) if ["open/7", "dev/7"].contains(&path.as_str()));
        let is_gap = seen.gaps.iter().any(|gap| gap.contains("it leads through /proc/self by another way"));
        assert!(is_gap || !facts.iter().any(|(ask, _)| is_own(ask)), "{command}: {:?}", seen.gaps);
        facts.retain(|(ask, _)| !is_own(ask));
        facts.sort_by_key(|fact| format!("{fact:?}"));
        (facts, seen.gaps)
    };
    let link = |path: &str, to: &str| (Ask::Link(path.to_owned()), Got::Found(format!("link {to}")));
    let files = ["one/f", "now/f"].map(|path| Ask::File(path.to_owned()));
    for (command, file) in [
        ("read x < /proc/self/cgroup", None),
        ("read x < /proc/thread-self/cgroup", None),
        ("read x < /proc/$$/cgroup", None),
        ("read x < /proc/$$/task/$$/cgroup", None),
        ("read x < /proc/mounts", None),
        ("read x < group", None),
        ("test -e /proc/self/cwd/now/f", Some("now/f")),
        ("exec 7< one/f; read x < /proc/self/fd/7", Some("one/f")),
        ("exec 7< one/f; read x < /proc/$$/fd/7", Some("one/f")),
        ("exec 7< one/f; read x < /dev/fd/7", Some("one/f")),
        ("exec 7< one/f; read x < open/7", Some("one/f")),
        ("exec 7< one/f; read x < dev/7", Some("one/f")),
        ("exec < one/f; read x < /dev/stdin", Some("one/f")),
    ] {
        let (first, gaps) = asks(command);
        let of_proc = |(ask, _): &&(Ask, Got)| matches!(ask, Ask::Link(path) if path.starts_with("/proc/"));
        assert_eq!(first.iter().filter(of_proc).collect::<Vec<_>>(), Vec::<&(Ask, Got)>::new(), "{command}");
        assert_eq!(asks(command), (first.clone(), gaps), "another process has other answers: {command}");
        let of_it: Vec<&Ask> = first.iter().map(|(ask, _)| ask).filter(|ask| files.contains(ask)).collect();
        assert_eq!(of_it, file.map(|path| Ask::File(path.to_owned())).iter().collect::<Vec<_>>(), "{command}");
    }
    let now = || asks("test -e now/f").0.into_iter().find(|(ask, _)| *ask == Ask::Link("now".to_owned()));
    assert_eq!(now(), Some(link("now", "one")));
    std::fs::remove_file(scratch.at.join("now")).expect("it goes");
    std::os::unix::fs::symlink("two", scratch.at.join("now")).expect("the link is turned");
    assert_eq!(now(), Some(link("now", "two")));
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

/// A process starts with the client's priority, so a renice between two runs changes what it would find. Only a process that
/// asks for its own, or for that of another one of its unit, has it as a question.
#[test]
fn only_a_process_that_asks_for_a_priority_has_it_as_a_question() {
    let scratch = Scratch::new("priority");
    let settings = settings(&scratch.at);
    let odd = common::program(env!("CARGO_BIN_EXE_odd"));
    let nice = Ask::Host("nice".to_owned());
    let lines = [
        (format!("{odd} own-priority getpriority > /dev/null"), true),
        ("cat /proc/self/stat > /dev/null".to_owned(), true),
        ("sleep 5 & cat /proc/$!/stat > /dev/null; kill $!".to_owned(), true),
        ("sleep 5 & cat /proc/$!/status > /dev/null; kill $!".to_owned(), false),
        ("uname > /dev/null".to_owned(), false),
        ("cat /proc/self/status > /dev/null".to_owned(), false),
    ];
    for (line, asks) in lines {
        let (ended, seen) = run(&scratch.at, &settings, &line);
        assert!(ended == 0 && !seen.gaps.iter().any(|gap| gap.starts_with("process: ")), "{line}: {:?}", seen.gaps);
        assert_eq!(asked(&all(&seen), &nice), asks.then(|| answer::host("nice")), "{line}");
    }
    let (_, seen) = run(&scratch.at, &settings, &format!("{odd} probe getpriority {}", std::process::id()));
    let is_gap = |gap: &String| gap.starts_with("process: it asks for the priority of another process");
    assert!(seen.gaps.iter().any(is_gap), "{:?}", seen.gaps);
    let limits = answer::host("limits");
    assert!(
        matches!(&limits, Got::Found(text) if text.split(", ").count() == 16 && !text.contains("nice")),
        "{limits:?}"
    );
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
    assert!(seen.missing().is_some(), "{seen:?}");
}

#[test]
fn a_fact_of_the_machine_that_the_client_accepts_is_named_and_not_asked() {
    let scratch = Scratch::new("accepted-fact");
    let mut settings = settings(&scratch.at);
    settings.accepted = vec!["host: uname".to_owned()];
    let (_, seen) = run(&scratch.at, &settings, "uname > /dev/null");
    let facts = all(&seen);
    assert_eq!(asked(&facts, &Ask::Host("uname".to_owned())), None);
    assert!(asked(&facts, &Ask::Host("limits".to_owned())).is_some(), "only what it named is accepted");
    assert!(seen.accepted.contains("host: uname"), "{:?}", seen.accepted);
}

/// Only the very text, or a beginning that ends with `*`: `host: unam` takes nothing.
#[test]
fn a_fact_of_the_machine_is_accepted_by_its_very_name_or_by_a_beginning_that_ends_with_a_star() {
    for (accepted, is_accepted) in [("host: unam", false), ("host: unam*", true), ("host: uname", true)] {
        let scratch = Scratch::new(&format!("accepted-fact-{}", accepted.len()));
        let mut settings = settings(&scratch.at);
        settings.accepted = vec![accepted.to_owned()];
        let (_, seen) = run(&scratch.at, &settings, "uname > /dev/null");
        let facts = all(&seen);
        assert_eq!(asked(&facts, &Ask::Host("uname".to_owned())).is_none(), is_accepted, "{accepted}");
        assert_eq!(seen.accepted.contains("host: uname"), is_accepted, "{accepted}: {:?}", seen.accepted);
    }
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

/// The work can set its output so that a full pipe refuses more, and the recorder's program has the same pipe.
#[test]
fn a_late_reader_gets_all_that_the_program_says_and_its_exit_code() {
    use std::io::{ErrorKind, Read, Write};
    use std::os::fd::AsRawFd;
    let program = || std::process::Command::new(common::program(env!("CARGO_BIN_EXE_incremental-observe")));
    let (mut from, mut to) = std::io::pipe().unwrap();
    // SAFETY: the call changes the setting of this pipe alone.
    assert_eq!(unsafe { libc::fcntl(to.as_raw_fd(), libc::F_SETFL, libc::O_NONBLOCK) }, 0);
    let mut full = 0;
    loop {
        match to.write(&[b'.'; 4096]) {
            Ok(more) => full += more,
            Err(error) if error.kind() == ErrorKind::WouldBlock => break,
            Err(error) => panic!("{error}"),
        }
    }
    let option = format!("--{}", "no".repeat(10_000));
    let said = [vec!["probe"], vec!["run", &option]].map(|words| {
        let mut late =
            program().args(&words).stdout(to.try_clone().unwrap()).stderr(to.try_clone().unwrap()).spawn().unwrap();
        let until = std::time::Instant::now() + std::time::Duration::from_millis(300);
        while late.try_wait().unwrap().is_none() && std::time::Instant::now() < until {
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
        let at_once = program().args(&words).output().unwrap();
        let all = [at_once.stdout, at_once.stderr].concat();
        let mut got = vec![0; full + all.len()];
        assert!(late.try_wait().unwrap().is_none(), "{words:?}: it ended before anybody read: {:?}", late.wait());
        from.read_exact(&mut got).unwrap();
        // So that the pipe is full for the next one.
        to.write_all(&vec![b'.'; full]).unwrap();
        assert_eq!(String::from_utf8_lossy(&got[full..]), String::from_utf8_lossy(&all), "{words:?}");
        (late.wait().unwrap().code(), at_once.status.code())
    });
    assert_eq!(said, [(Some(0), Some(0)), (Some(64), Some(64))]);
}
