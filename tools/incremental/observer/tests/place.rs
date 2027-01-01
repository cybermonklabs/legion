//! What work can read about itself that says where the root is. A result of such work holds in its checkout alone, so the record
//! has the question where the root is ([`observer::Ask::Place`]).

mod common;

use common::Scratch;
use observer::{Ask, Settings};
use std::ffi::OsString;
use std::io::Write as _;
use std::path::Path;
use std::sync::LazyLock;

static ODD: LazyLock<&str> = LazyLock::new(|| common::program(env!("CARGO_BIN_EXE_odd")));

/// Whether this program has the question, started in `dir` with this in `WHERE`.
fn knows(root: &Path, dir: &Path, words: &[&str], given: &str) -> bool {
    all_of(root, dir, words, given, &[]).contains(&Ask::Place(String::new()))
}

/// The questions about places of this program, where the client named these beside the root.
fn all_of(root: &Path, dir: &Path, words: &[&str], given: &str, places: &[(&str, &str)]) -> Vec<Ask> {
    let command: Vec<OsString> = words.iter().map(OsString::from).collect();
    let env =
        [("PATH", "/usr/bin:/bin"), ("WHERE", given)].map(|(name, value)| (name.to_owned(), OsString::from(value)));
    let settings = Settings { variables: vec!["PATH".to_owned(), "WHERE".to_owned()], ..common::settings(root) };
    let mut watched = observer::start(&command, dir, &env, &settings, false).expect("it starts");
    assert_eq!(watched.wait().expect("it ends"), 0, "{words:?}");
    watched.places(places.iter().map(|(name, at)| ((*name).to_owned(), at.as_bytes().to_vec())).collect());
    let seen = watched.whole(&[]);
    let made: Vec<&String> = seen.gaps.iter().filter(|gap| gap.starts_with("process: ")).collect();
    assert!(made.is_empty(), "the look at itself is a gap: {made:?}");
    let all = common::all(&seen).into_iter().map(|(ask, _)| ask);
    all.filter(|ask| matches!(ask, Ask::Place(_) | Ask::Told(..))).collect()
}

/// Each way to the variables that a process was started with. No library call shows what the kernel hands out.
static ENVIRON: LazyLock<[Vec<&str>; 6]> = LazyLock::new(|| {
    [
        vec!["/bin/cat", "/proc/self/environ"],
        vec!["/bin/cat", "/proc/thread-self/environ"],
        vec!["/usr/bin/env", "-C", "/proc/self", "cat", "environ"],
        vec![*ODD, "raw", "openat", "/proc/self/environ"],
        // By its number.
        vec![*ODD, "own-reads", "environ"],
        vec![*ODD, "own-reads", "task", "environ"],
    ]
});

#[test]
fn who_reads_its_variables_knows_the_root_that_one_holds() {
    let scratch = Scratch::new("place-environ");
    let below = scratch.at.join("x").display().to_string();
    for words in ENVIRON.iter() {
        assert!(knows(&scratch.at, &scratch.at, words, &below), "{words:?}");
        assert!(!knows(&scratch.at, &scratch.at, words, "/nowhere/x"), "the control, with no root in it: {words:?}");
    }
    assert!(!knows(&scratch.at, &scratch.at, &["/bin/cat", "/proc/self/limits"], &below), "the control: another file");
    assert!(
        !knows(&scratch.at, &scratch.at, &[*ODD, "own-reads", "limits"], &below),
        "the control: another file, by its number"
    );
}

#[test]
fn a_program_that_reads_the_variables_of_who_started_it_knows_the_root_that_one_holds() {
    let scratch = Scratch::new("place-another");
    let below = scratch.at.join("x").display().to_string();
    assert!(knows(&scratch.at, &scratch.at, &[*ODD, "child-reads", "environ"], &below));
    assert!(!knows(&scratch.at, &scratch.at, &[*ODD, "child-reads", "environ"], "/nowhere"), "the control");
    assert!(!knows(&scratch.at, &scratch.at, &[*ODD, "child-reads", "status"], &below), "nothing of it is there");
}

#[test]
fn who_reads_its_arguments_knows_the_root_that_one_holds() {
    let scratch = Scratch::new("place-cmdline");
    let below = scratch.at.join("x").display().to_string();
    // It looks for this among its arguments, so it finds it.
    let looks = |given: &str, file| knows(&scratch.at, &scratch.at, &["/bin/grep", "-c", given, file], "");
    for file in ["/proc/self/cmdline", "/proc/thread-self/cmdline"] {
        assert!(looks(&below, file), "{file}");
        assert!(!looks("/nowhere/x", file), "the control, with no root in it: {file}");
    }
    let other = ["/bin/grep", "-c", "-e", &below, "-e", "Max", "/proc/self/limits"];
    assert!(!knows(&scratch.at, &scratch.at, &other, ""), "the control: another file");
}

#[test]
fn the_root_counts_by_the_name_that_the_client_gave_and_by_its_real_one() {
    let scratch = Scratch::new("place-link");
    std::fs::create_dir(scratch.at.join("real")).unwrap();
    std::os::unix::fs::symlink("real", scratch.at.join("link")).unwrap();
    let (real, link) = (scratch.at.join("real"), scratch.at.join("link"));
    for given in [&real, &link] {
        assert!(knows(&link, &real, &ENVIRON[0], given.to_str().unwrap()), "{given:?}");
    }
}

/// Its own file stands there too. The controls run a program from elsewhere, which nothing there tells of the root.
#[test]
fn who_reads_its_map_knows_the_root_by_each_file_there() {
    let scratch = Scratch::new("place-maps");
    scratch.write("data.txt", "data");
    std::fs::create_dir(scratch.at.join("bin")).unwrap();
    common::copy_program(*ODD, &scratch.at.join("bin/odd"));
    for name in ["maps", "smaps", "numa_maps"] {
        let at = format!("/proc/self/{name}");
        if !Path::new(&at).exists() {
            println!("UNKNOWN: this kernel has no {at}");
            continue;
        }
        let knows = |words: &[&str]| knows(&scratch.at, &scratch.at, words, "/nowhere/x");
        assert!(knows(&[*ODD, "mapped", ".", &at, "data.txt"]), "{name}");
        assert!(knows(&[*ODD, "mapped", "/proc/self", name, "data.txt"]), "{name}, by its relative name");
        assert!(knows(&["bin/odd", "mapped", ".", &at]), "{name}: its own file");
        assert!(!knows(&[*ODD, "mapped", ".", &at]), "the control, which maps nothing of the root: {name}");
        assert!(!knows(&[*ODD, "mapped", ".", &at, "/bin/cat"]), "the control, which maps another file: {name}");
        assert!(!knows(&["bin/odd", "mapped", ".", "/proc/self/status"]), "the control, which reads no map: {name}");
    }
}

/// The C library looks into the map for the first thread's stack, as each program in Rust starts, and tells nobody what files
/// stand there. So this program, which lies below the root, can hold elsewhere. Only that look is let go: it has its name of the
/// map from the library's own file.
#[test]
fn what_the_c_library_reads_in_the_map_tells_nobody_and_what_anybody_else_reads_there_does() {
    let (scratch, elsewhere) = (Scratch::new("place-stack"), Scratch::new("place-stack-library"));
    std::fs::create_dir(scratch.at.join("bin")).unwrap();
    common::copy_program(*ODD, &scratch.at.join("bin/odd"));
    for of in [&scratch, &elsewhere] {
        of.write("libc.so.7", "/proc/self/maps\0");
        of.write("other.so.7", "/proc/self/maps\0");
    }
    let outside = |name: &str| elsewhere.at.join(name).display().to_string();
    let knows = |words: &[&str]| knows(&scratch.at, &scratch.at, &[&["bin/odd"][..], words].concat(), "/nowhere/x");
    assert!(!knows(&["stack"]), "the library's look, at the start and once more");
    assert!(knows(&["stack", "/proc/self/maps"]), "the program's own look after that one");
    assert!(knows(&["opens-its-map-by", "own"]), "a text in the read-only part of the program");
    assert!(!knows(&["opens-its-map-by", &outside("libc.so.7")]), "a text of a library with this name");
    assert!(knows(&["opens-its-map-by", &outside("other.so.7")]), "a text of another library");
    assert!(knows(&["opens-its-map-by", "libc.so.7"]), "a library with this name below the root");
    for by in ["0", "1"] {
        assert!(knows(&["reads-its-map-by-number", by]), "{by}");
    }
}

/// The same for a program in C. Where the C library is part of the program's own file, nobody can tell whose look it is. Such a
/// program knows the root already as it starts, since the library then asks the kernel for the program's path.
#[test]
fn a_program_with_the_c_library_in_its_own_file_knows_the_root_and_one_that_loads_it_does_not() {
    let scratch = Scratch::new("place-static");
    let source = "#define _GNU_SOURCE\n#include <pthread.h>\nint main(int n, char **all) {\n  pthread_attr_t is;\n  \
                  return n > 1 ? 0 : pthread_getattr_np(pthread_self(), &is);\n}\n";
    scratch.write("stack.c", source);
    for (kind, counts) in [("-static", true), ("-pthread", false)] {
        let cc =
            std::process::Command::new("cc").args([kind, "stack.c", "-o", "stack"]).current_dir(&scratch.at).output();
        if !cc.as_ref().is_ok_and(|cc| cc.status.success()) {
            println!("UNKNOWN: no C compiler here makes a program with {kind}: {cc:?}");
            continue;
        }
        for words in [&["./stack"][..], &["./stack", "nothing"]] {
            assert_eq!(knows(&scratch.at, &scratch.at, words, "/nowhere/x"), counts, "{kind}: {words:?}");
        }
    }
}

/// Which variables say where a place is to a program that is started with them, each with the name of the place.
fn told(root: &Path, words: &[&str], given: &str, places: &[(&str, &str)]) -> Vec<(String, String)> {
    let all = all_of(root, root, words, given, places).into_iter();
    all.map(|ask| match ask {
        Ask::Told(name, place) => (name, place),
        other => panic!("{words:?} knows a place by itself: {other:?}"),
    })
    .collect()
}

#[test]
fn a_program_that_is_started_with_the_root_in_a_variable_is_told_where_it_is() {
    let scratch = Scratch::new("place-told");
    let below = format!("{}/x", scratch.at.display());
    let (far, set) = (format!("{}{below}", "a".repeat(10_000)), format!("WHERE={below}"));
    let one = vec![("WHERE".to_owned(), String::new())];
    let many: Vec<String> = (0..100).map(|n| format!("N{n}={n}")).chain([set.clone()]).collect();
    for call in ["execve", "execveat"] {
        let told = |words: &[&str], given: &str| {
            told(&scratch.at, &[&[*ODD, "becomes", call, "/bin/true"][..], words].concat(), given, &[])
        };
        assert_eq!(told(&[&set], "/nowhere"), one, "{call}");
        assert_eq!(told(&[&format!("WHERE={far}")], "/nowhere"), one, "{call}, after much else in the value");
        let many: Vec<&str> = many.iter().map(String::as_str).collect();
        assert_eq!(told(&many, "/nowhere"), one, "{call}, after a hundred others");
        assert!(told(&["WHERE=/other"], "/nowhere").is_empty(), "{call}, the control: no root in it");
        // The client gave the work this very variable, and has a question for it.
        assert!(told(&[], &below).is_empty(), "{call}, the control: the client's own");
        assert_eq!(told(&[&format!("OTHER={below}")], &below), [("OTHER".to_owned(), String::new())], "{call}");
    }
    assert!(told(&scratch.at, &[*ODD, "becomes", "execve-none", "/bin/true"], &below, &[]).is_empty(), "it gets none");
}

#[test]
fn another_place_is_told_by_its_path_from_the_root() {
    let scratch = Scratch::new("place-other");
    let words = [*ODD, "becomes", "execve", "/bin/true", "WHERE=build/lib/x"];
    let places = [("lib", "build/lib"), ("doc", "build/doc")];
    assert_eq!(told(&scratch.at, &words, "/nowhere", &places), [("WHERE".to_owned(), "lib".to_owned())]);
    assert!(told(&scratch.at, &words, "/nowhere", &[]).is_empty(), "the control: nobody named that place");
}

/// The client can name a place before the read and after it: a plug-in names its places once it runs, and can have read such a
/// text by then. It reads only after a line comes. The shell asks where it is itself, so the question for the root is there each time.
#[test]
fn who_reads_what_holds_another_place_has_the_question_for_it() {
    let scratch = Scratch::new("place-read");
    let asks = |text: &str, places: &[(&str, &str)], is_late: bool| {
        let line = format!("read go; exec grep -c {text} /proc/self/cmdline");
        let command = ["/bin/sh", "-c", &line].map(OsString::from);
        let env = [("PATH".to_owned(), OsString::from("/usr/bin:/bin"))];
        let settings = common::settings(&scratch.at);
        let mut watched = observer::start(&command, &scratch.at, &env, &settings, true).expect("it starts");
        let (mut to, from) = watched.pipes().expect("its pipes");
        let named = places.iter().map(|(name, at)| ((*name).to_owned(), at.as_bytes().to_vec())).collect::<Vec<_>>();
        if !is_late {
            watched.places(named.clone());
        }
        to.write_all(b"go\n").expect("it reads");
        drop((to, std::io::read_to_string(from).expect("what it says")));
        assert_eq!(watched.wait().expect("it ends"), 0, "{line}");
        if is_late {
            watched.places(named);
        }
        let all = common::all(&watched.whole(&[])).into_iter().map(|(ask, _)| ask);
        all.filter(|ask| matches!(ask, Ask::Place(name) if !name.is_empty())).collect::<Vec<_>>()
    };
    let places = [("lib", "build/lib"), ("doc", "build/doc")];
    for is_late in [false, true] {
        let asks = |text, places| asks(text, places, is_late);
        assert_eq!(asks("build/lib/x", &places), [Ask::Place("lib".to_owned())], "named after the read: {is_late}");
        assert!(asks("build/lib/x", &[]).is_empty(), "the control: nobody named that place");
        assert!(asks("build/other", &places).is_empty(), "the control: it holds no place");
    }
}

#[test]
fn a_start_with_variables_that_nobody_can_read_counts_as_one_with_the_root() {
    let scratch = Scratch::new("place-bad");
    let knows = |call| knows(&scratch.at, &scratch.at, &[*ODD, "becomes", call, "/bin/true"], "/nowhere");
    assert!(knows("execve-bad"));
    assert!(!knows("execve"), "the control");
}
