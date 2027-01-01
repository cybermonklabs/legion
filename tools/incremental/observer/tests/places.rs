//! The record says which programs learned where the root is, and a piped process can write its errors into its output.

mod common;

use common::copy_program;
use observer::{Ask, Seen, Settings, Way};
use std::collections::BTreeSet;
use std::ffi::OsString;
use std::io::Read;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicUsize, Ordering::SeqCst};

/// The ways in which this machine lets the recorder watch.
fn ways() -> Vec<Way> {
    if observer::can_notify() { vec![Way::Notify, Way::Trace] } else { vec![Way::Trace] }
}

/// Runs these words under the recorder in a new directory, which is the root, with `{d}` for that directory. Gives what the
/// process wrote, the record of the whole process, and the directory.
fn run(words: &[&str], way: Way, errors: bool) -> (String, Seen, PathBuf) {
    run_with(words, way, errors, "/usr/bin:/bin", |_| ())
}

/// As [`run`], with this `PATH`, where `{d}` is the directory too, and what `setup` puts into the directory first. In each run
/// the record asks where the root is where it names who learned that, and only there: a client lets the question go for programs
/// that it knows, so a way to learn it that names nobody would let a result hold elsewhere that does not.
fn run_with(words: &[&str], way: Way, errors: bool, path: &str, setup: impl Fn(&Path)) -> (String, Seen, PathBuf) {
    static NUMBER: AtomicUsize = AtomicUsize::new(0);
    let place =
        std::env::temp_dir().join(format!("observer-places-{}-{}", std::process::id(), NUMBER.fetch_add(1, SeqCst)));
    std::fs::create_dir_all(&place).unwrap();
    let place = place.canonicalize().unwrap();
    std::fs::write(place.join("f"), "text\n").unwrap();
    setup(&place);
    let of = |word: &str| word.replace("{d}", place.to_str().unwrap());
    let command: Vec<OsString> = words.iter().map(|word| of(word).into()).collect();
    let settings = Settings { root: place.clone(), way, errors_into_output: errors, ..Settings::default() };
    let env = [("PATH".to_owned(), OsString::from(of(path)))];
    let mut watched = observer::start(&command, &place, &env, &settings, true).expect("it starts");
    let (to, mut from) = watched.pipes().expect("its pipes");
    drop(to);
    let mut text = String::new();
    from.read_to_string(&mut text).expect("what it says");
    assert_eq!(watched.wait().expect("it ends"), 0, "{words:?}");
    let seen = watched.whole(&[]);
    assert_eq!(asks_the_place(&seen), !seen.knows_root.is_empty(), "{way:?}: {words:?}: {:?}", seen.knows_root);
    (text, seen, place)
}

/// Whether the record asks where the root is.
fn asks_the_place(seen: &Seen) -> bool {
    let facts = seen.asked.iter().chain(seen.shared.iter().flat_map(|(_, facts)| facts));
    facts.into_iter().any(|(ask, _)| matches!(ask, Ask::Place(name) | Ask::Told(_, name) if name.is_empty()))
}

fn real(program: &str) -> String {
    Path::new(program).canonicalize().unwrap().display().to_string()
}

/// `pwd` asks for the directory that it is in, and `cat` is given a whole path below the root: the record names each by the
/// real path of its program. `true` does neither, and is the control: no program, and no question of the place.
#[test]
fn the_record_names_the_programs_that_learned_where_the_root_is() {
    for way in ways() {
        let (said, seen, place) = run(&["/bin/pwd"], way, false);
        assert_eq!(said.trim(), place.display().to_string(), "{way:?}");
        assert_eq!(seen.knows_root, BTreeSet::from([real("/bin/pwd")]), "{way:?}");
        assert!(asks_the_place(&seen), "{way:?}: the place of the root is asked");
        let (_, seen, _) = run(&["/bin/cat", "{d}/f"], way, false);
        assert_eq!(seen.knows_root, BTreeSet::from([real("/bin/cat")]), "{way:?}");
        assert!(asks_the_place(&seen), "{way:?}");
        let (_, seen, _) = run(&["/bin/cat", "f"], way, false);
        assert_eq!(seen.knows_root, BTreeSet::new(), "{way:?}: a path from here names no root");
        let (_, seen, _) = run(&["/bin/true"], way, false);
        assert_eq!(seen.knows_root, BTreeSet::new(), "{way:?}");
        assert!(!asks_the_place(&seen), "{way:?}");
    }
}

/// A link of the kernel gives the whole path of the directory too, also to a program that comes to it by a link that the work
/// made. The control: a link that names no place gives none. The shell gives no `PWD`, which would tell each of them already.
#[test]
fn a_link_of_the_work_into_proc_tells_where_the_root_is() {
    for way in ways() {
        for by in ["/proc/self/cwd", "l/cwd", "./l/cwd"] {
            let line = format!("unset PWD; ln -s /proc/self l; readlink {by}; rm l");
            let (said, seen, place) = run(&["/bin/sh", "-c", &line], way, false);
            assert_eq!(said.trim(), place.display().to_string(), "{way:?}, {by}");
            assert!(seen.knows_root.contains(&real("/bin/readlink")), "{way:?}, {by}: {:?}", seen.knows_root);
            assert!(asks_the_place(&seen), "{way:?}, {by}");
        }
        let (said, seen, _) = run(&["/bin/sh", "-c", "unset PWD; ln -s f l; readlink l; rm l"], way, false);
        assert_eq!(said, "f\n", "{way:?}");
        assert!(!seen.knows_root.contains(&real("/bin/readlink")), "{way:?}: {:?}", seen.knows_root);
    }
}

/// The program of the work lies below the root, and is given by its whole path or found in a directory of `PATH` there.
/// That path is the recorder's start, which the client gave, and names no program. The control: `sh` starts the same
/// program by that path, and is named. So is the program then, since a shell tells each where it is, in `PWD`.
#[test]
fn the_start_of_the_work_names_no_program() {
    let t = |place: &Path| copy_program("/bin/true", &place.join("t"));
    for way in ways() {
        let (_, seen, _) = run_with(&["{d}/t"], way, false, "/usr/bin:/bin", t);
        assert_eq!(seen.knows_root, BTreeSet::new(), "{way:?}: given by its whole path");
        assert!(!asks_the_place(&seen), "{way:?}");
        let (_, seen, _) = run_with(&["t"], way, false, "{d}:/usr/bin:/bin", t);
        assert_eq!(seen.knows_root, BTreeSet::new(), "{way:?}: found in PATH");
        let (_, seen, place) = run_with(&["/bin/sh", "-c", "{d}/t"], way, false, "/usr/bin:/bin", t);
        let both = [real("/bin/sh"), place.join("t").display().to_string()];
        assert_eq!(seen.knows_root, BTreeSet::from(both), "{way:?}: sh started it");
        assert!(asks_the_place(&seen), "{way:?}");
    }
}

/// A program learns where the root is also from what the kernel says of a process, and from a variable that it is started with. A
/// client that lets the place of the root go for programs that it knows has to hear of these too. For a script that is its
/// interpreter. The controls: the same with no root in it, which names nobody.
#[test]
fn a_program_that_learns_where_the_root_is_in_another_way_is_named_too() {
    let odd = common::program(env!("CARGO_BIN_EXE_odd"));
    let script = |place: &Path| {
        use std::os::unix::fs::PermissionsExt as _;
        std::fs::write(place.join("s"), "#! /bin/true\n").unwrap();
        std::fs::set_permissions(place.join("s"), std::fs::Permissions::from_mode(0o755)).unwrap();
    };
    let starts = |word: &'static str, program: &'static str| vec!["/usr/bin/env", word, program];
    let (rooted, plain) = ("{d}:/usr/bin:/bin", "/usr/bin:/bin");
    for way in ways() {
        for (words, path, knows) in [
            (vec!["/bin/cat", "/proc/self/environ"], rooted, vec!["/bin/cat"]),
            (vec!["/bin/cat", "/proc/self/environ"], plain, vec![]),
            (starts("WHERE={d}/x", "/bin/true"), plain, vec!["/usr/bin/env", "/bin/true"]),
            (starts("WHERE=/other", "/bin/true"), plain, vec![]),
            (starts("WHERE={d}/x", "./s"), plain, vec!["/usr/bin/env", "/bin/true"]),
            (starts("WHERE=/other", "./s"), plain, vec![]),
            (vec![odd, "becomes", "execve-bad", "/bin/true"], plain, vec![odd, "/bin/true"]),
            (vec![odd, "mapped", ".", "/proc/self/maps", "f"], plain, vec![odd]),
            (vec![odd, "mapped", ".", "/proc/self/maps"], plain, vec![]),
            (vec!["/bin/readlink", "/proc/self/cwd"], plain, vec!["/bin/readlink"]),
            (vec!["/bin/readlink", "/proc/self/exe"], plain, vec![]),
            // Each that gets the variable, and not only the first.
            (
                vec!["/usr/bin/env", "WHERE={d}/x", "/usr/bin/nice", "/bin/true"],
                plain,
                vec!["/usr/bin/env", "/usr/bin/nice", "/bin/true"],
            ),
        ] {
            let (_, seen, _) = run_with(&words, way, false, path, script);
            let knows: BTreeSet<String> = knows.into_iter().map(real).collect();
            assert_eq!(seen.knows_root, knows, "{way:?}: {words:?}, PATH {path}");
        }
    }
}

/// With `errors_into_output` what the process writes to its standard error comes out of the same pipe as its output. Without
/// it, that goes where the errors of this process go, and the pipe has the output alone.
#[test]
fn a_piped_process_can_write_its_errors_into_its_output() {
    for way in ways() {
        let words = ["/bin/sh", "-c", "echo out; echo err >&2"];
        let (said, ..) = run(&words, way, true);
        assert_eq!(said, "out\nerr\n", "{way:?}");
        let (said, ..) = run(&words, way, false);
        assert_eq!(said, "out\n", "{way:?}");
    }
}

/// `/proc` can be mounted at another place too, as below the root of another system. What is below it there is the process that looks as well.
#[test]
fn what_a_process_reads_of_itself_by_another_name_of_proc_is_a_gap() {
    const INSIDE: &str = "OBSERVER_TEST_HAS_PROC_TWICE";
    if std::env::var_os(INSIDE).is_none() {
        let name = "what_a_process_reads_of_itself_by_another_name_of_proc_is_a_gap";
        let mut alone = std::process::Command::new("unshare");
        alone
            .args(["-Urm"])
            .arg(std::env::current_exe().unwrap())
            .args(["--exact", name, "--nocapture"])
            .env(INSIDE, "yes");
        let done = alone.output().expect("a process with mounts of its own");
        let said = format!("{}{}", String::from_utf8_lossy(&done.stdout), String::from_utf8_lossy(&done.stderr));
        if let Some(why) = said.lines().find(|line| line.starts_with("UNKNOWN: ") || line.starts_with("unshare: ")) {
            println!("UNKNOWN: /proc can have no other name here: {why}");
            return;
        }
        assert!(done.status.success() && said.contains("1 passed"), "{said}");
        return;
    }
    let mount = |place: &Path| {
        std::fs::create_dir(place.join("on")).unwrap();
        let mut mount = std::process::Command::new("mount");
        let done = mount.args(["--rbind", "/proc"]).arg(place.join("on")).output().unwrap();
        if !done.status.success() {
            println!("UNKNOWN: {}", String::from_utf8_lossy(&done.stderr).trim());
        }
        std::fs::create_dir(place.join("in")).unwrap();
        std::fs::write(place.join("in/a"), "text\n").unwrap();
    };
    for way in ways() {
        for (what, has_gap) in [
            ("read x < {d}/on/version", false),
            ("read x < {d}/on/self/cwd/a", true),
            ("read x < {d}/on/self/fd/../cwd/a", true),
            ("exec 7< a; read x < {d}/on/self/fd/7", true),
            ("[ -e {d}/on/self/fd/7 ]; exec 7< a", true),
            ("read x < {d}/on/self/status", true),
            ("ln -s {d}/on/self/cwd l; read x < l/a", true),
        ] {
            let line = format!("cd in; {what}");
            let (_, seen, place) = run_with(&["/bin/sh", "-c", &line], way, false, "/usr/bin:/bin", mount);
            if !place.join("on/self").exists() {
                return;
            }
            let is_named = seen.gaps.iter().any(|gap| gap.starts_with("process: "));
            assert_eq!(is_named, has_gap, "{way:?}: {what}: {:?}", seen.gaps);
        }
    }
}
