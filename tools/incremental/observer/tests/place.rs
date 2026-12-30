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
    let command: Vec<OsString> = words.iter().map(OsString::from).collect();
    let env =
        [("PATH", "/usr/bin:/bin"), ("WHERE", given)].map(|(name, value)| (name.to_owned(), OsString::from(value)));
    let settings = Settings { variables: vec!["PATH".to_owned(), "WHERE".to_owned()], ..common::settings(root) };
    let mut watched = observer::start(&command, dir, &env, &settings, false).expect("it starts");
    assert_eq!(watched.wait().expect("it ends"), 0, "{words:?}");
    let seen = watched.whole(&[]);
    let made: Vec<&String> = seen.gaps.iter().filter(|gap| gap.starts_with("process: ")).collect();
    assert!(made.is_empty(), "the look at itself is a gap: {made:?}");
    common::asked(&common::all(&seen), &Ask::Place(String::new())).is_some()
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
fn what_another_process_was_started_with_is_nothing_that_a_process_reads_about_itself() {
    let scratch = Scratch::new("place-another");
    let below = scratch.at.join("x").display().to_string();
    assert!(!knows(&scratch.at, &scratch.at, &[ODD, "child-reads", "environ"], &below));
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
