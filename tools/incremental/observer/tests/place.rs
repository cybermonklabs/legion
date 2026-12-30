//! What work can read about itself that says where the root is. A result of such work holds in its checkout alone, so the record
//! has the question where the root is ([`observer::Ask::Place`]).

mod common;

use common::Scratch;
use observer::{Ask, Settings};
use std::ffi::OsString;
use std::path::Path;

const ODD: &str = env!("CARGO_BIN_EXE_odd");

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
const ENVIRON: &[&[&str]] = &[
    &["/bin/cat", "/proc/self/environ"],
    &["/bin/cat", "/proc/thread-self/environ"],
    &["/usr/bin/env", "-C", "/proc/self", "cat", "environ"],
    &[ODD, "raw", "openat", "/proc/self/environ"],
];

#[test]
fn who_reads_its_variables_knows_the_root_that_one_holds() {
    let scratch = Scratch::new("place-environ");
    let below = scratch.at.join("x").display().to_string();
    for words in ENVIRON {
        assert!(knows(&scratch.at, &scratch.at, words, &below), "{words:?}");
        assert!(!knows(&scratch.at, &scratch.at, words, "/nowhere/x"), "the control, with no root in it: {words:?}");
    }
    assert!(!knows(&scratch.at, &scratch.at, &["/bin/cat", "/proc/self/limits"], &below), "the control: another file");
}

#[test]
fn a_program_that_reads_the_variables_of_who_started_it_knows_the_root_that_one_holds() {
    let scratch = Scratch::new("place-another");
    let below = scratch.at.join("x").display().to_string();
    assert!(knows(&scratch.at, &scratch.at, &[ODD, "child-reads", "environ"], &below));
    assert!(!knows(&scratch.at, &scratch.at, &[ODD, "child-reads", "environ"], "/nowhere"), "the control");
    assert!(!knows(&scratch.at, &scratch.at, &[ODD, "child-reads", "status"], &below), "nothing of it is there");
}

#[test]
fn the_root_counts_by_the_name_that_the_client_gave_and_by_its_real_one() {
    let scratch = Scratch::new("place-link");
    std::fs::create_dir(scratch.at.join("real")).unwrap();
    std::os::unix::fs::symlink("real", scratch.at.join("link")).unwrap();
    let (real, link) = (scratch.at.join("real"), scratch.at.join("link"));
    for given in [&real, &link] {
        assert!(knows(&link, &real, ENVIRON[0], given.to_str().unwrap()), "{given:?}");
    }
}

#[test]
fn who_reads_its_map_knows_the_root_by_each_file_there_but_its_own_program() {
    let scratch = Scratch::new("place-maps");
    scratch.write("data.txt", "data");
    std::fs::create_dir(scratch.at.join("bin")).unwrap();
    std::fs::copy(ODD, scratch.at.join("bin/odd")).unwrap();
    for name in ["maps", "smaps", "numa_maps"] {
        let at = format!("/proc/self/{name}");
        for program in [ODD, "bin/odd"] {
            let knows =
                |words: &[&str]| knows(&scratch.at, &scratch.at, &[&[program][..], words].concat(), "/nowhere/x");
            if !Path::new(&at).exists() {
                println!("UNKNOWN: this kernel has no {at}");
                continue;
            }
            assert!(knows(&["mapped", ".", &at, "data.txt"]), "{program} {name}");
            assert!(knows(&["mapped", "/proc/self", name, "data.txt"]), "{program} {name}, by its relative name");
            assert!(!knows(&["mapped", ".", &at]), "the control, which maps nothing of the root: {program} {name}");
            assert!(
                !knows(&["mapped", ".", &at, "/bin/cat"]),
                "the control, which maps another file: {program} {name}"
            );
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
            told(&scratch.at, &[&[ODD, "becomes", call, "/bin/true"][..], words].concat(), given, &[])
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
    assert!(told(&scratch.at, &[ODD, "becomes", "execve-none", "/bin/true"], &below, &[]).is_empty(), "it gets none");
}

#[test]
fn another_place_is_told_by_its_path_from_the_root() {
    let scratch = Scratch::new("place-other");
    let words = [ODD, "becomes", "execve", "/bin/true", "WHERE=build/lib/x"];
    let places = [("lib", "build/lib"), ("doc", "build/doc")];
    assert_eq!(told(&scratch.at, &words, "/nowhere", &places), [("WHERE".to_owned(), "lib".to_owned())]);
    assert!(told(&scratch.at, &words, "/nowhere", &[]).is_empty(), "the control: nobody named that place");
}

#[test]
fn a_start_with_variables_that_nobody_can_read_counts_as_one_with_the_root() {
    let scratch = Scratch::new("place-bad");
    let knows = |call| knows(&scratch.at, &scratch.at, &[ODD, "becomes", call, "/bin/true"], "/nowhere");
    assert!(knows("execve-bad"));
    assert!(!knows("execve"), "the control");
}
