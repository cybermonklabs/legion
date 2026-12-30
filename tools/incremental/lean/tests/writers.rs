//! All that `leanplug` writes, with what keeps it from being written while the project is only a guess (`door.rs`).
#![allow(missing_docs)]

use leanplug::door;
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::Path;

/// A call that writes something which stays, starts a program that can, or says something to the user.
const CALLS: [&str; 14] = [
    "fs::write(",
    "fs::rename(",
    "fs::copy(",
    "fs::create_dir",
    "fs::remove_",
    "fs::hard_link(",
    "fs::set_permissions(",
    "File::create(",
    "OpenOptions",
    ".spawn()",
    ".output()",
    ".status()",
    "print!(",
    "println!(",
];

/// What stands before a writer.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
enum Before {
    /// It asks the door itself.
    Door,
    /// It runs a unit, or writes beside the outputs of one that come back. `Lake::start` and `Lake::outputs_come_back` ask the
    /// door for it, and the engine calls them behind its own gate.
    Unit,
    /// It is of a check, which never begins with a guess, and comes after the build.
    Check,
    /// It is of the thread that loads the project, and rests on no guess.
    Load,
    /// It writes below the directory for temporary files alone, or starts a program that says what a C compiler is.
    Asks,
    /// It says with which error the run ended.
    Ends,
    /// It is not in a program that is built for use.
    Test,
}

use Before::{Asks, Check, Door, Ends, Load, Test, Unit};

const WRITERS: [(&str, &str, Before); 24] = [
    ("check.rs", "ask", Check),
    ("check.rs", "drop", Check),
    ("check.rs", "request", Check),
    ("check.rs", "start", Check),
    ("compile.rs", "clear", Unit),
    ("compile.rs", "compile", Unit),
    ("compile.rs", "drop", Unit),
    ("compile.rs", "new", Unit),
    ("compile.rs", "publish", Unit),
    ("compile.rs", "run", Unit),
    ("compile.rs", "write_setup", Unit),
    ("door.rs", "tell", Door),
    ("hold.rs", "at", Test),
    ("kept.rs", "replace", Door),
    ("main.rs", "main", Ends),
    ("main.rs", "run", Door),
    ("native.rs", "run", Unit),
    ("native/cc.rs", "linker", Asks),
    ("native/cc.rs", "loaded_libraries", Asks),
    ("native/cc.rs", "probe_dir", Asks),
    ("native/cc.rs", "run", Asks),
    ("project.rs", "load", Load),
    ("taken.rs", "compile", Unit),
    ("toolchain.rs", "compare", Load),
];

/// The functions of a source that hold one of these calls, without those of its tests, and whether each asks the door.
fn writers(text: &str) -> BTreeMap<String, bool> {
    let text = text.split_once("#[cfg(test)]\nmod ").map_or(text, |(text, _)| text);
    let starts: Vec<usize> = text.match_indices("fn ").map(|(at, _)| at).filter(|at| is_item(text, *at)).collect();
    let ends = starts.iter().copied().skip(1).chain([text.len()]);
    let parts = starts.iter().copied().zip(ends).map(|(start, end)| &text[start..end]);
    let is_code = |line: &&str| !line.trim_start().starts_with("//");
    let of = parts.filter(|part| part.lines().filter(is_code).any(|line| CALLS.iter().any(|call| line.contains(call))));
    let name = |part: &str| part[3..].split(['(', '<']).next().unwrap().to_owned();
    of.map(|part| (name(part), ["door::pass()?", "    pass()?"].iter().any(|door| part.contains(door)))).collect()
}

/// Whether a function begins here, and not a word that ends so or a type.
fn is_item(text: &str, at: usize) -> bool {
    let line = &text[text[..at].rfind('\n').map_or(0, |end| end + 1)..at];
    line.split_whitespace().all(|word| word.starts_with("pub") || ["const", "unsafe"].contains(&word))
}

fn sources(dir: &Path, below: &str) -> Vec<(String, String)> {
    let mut all = Vec::new();
    for entry in fs::read_dir(dir).unwrap().map(Result::unwrap) {
        let name = format!("{below}{}", entry.file_name().to_str().unwrap());
        if entry.path().is_dir() {
            all.extend(sources(&entry.path(), &format!("{name}/")));
        } else if name.ends_with(".rs") {
            all.push((name, fs::read_to_string(entry.path()).unwrap()));
        }
    }
    all
}

/// Whoever adds one that writes says here what stands before it.
#[test]
fn all_that_writes_is_listed_with_what_stands_before_it() {
    let sources = sources(&Path::new(env!("CARGO_MANIFEST_DIR")).join("src"), "");
    let found: BTreeMap<(&str, String), bool> = sources
        .iter()
        .flat_map(|(file, text)| writers(text).into_iter().map(|(name, asks)| ((file.as_str(), name), asks)))
        .collect();
    let listed: BTreeSet<(&str, String)> = WRITERS.iter().map(|(file, name, _)| (*file, (*name).to_owned())).collect();
    assert_eq!(found.keys().cloned().collect::<BTreeSet<_>>(), listed);
    for (file, name, before) in WRITERS {
        assert!(before != Door || found[&(file, name.to_owned())], "{name} of {file} does not ask the door");
    }
    // Those that run a unit are behind the two functions by which the engine reaches them.
    let plug = &sources.iter().find(|(file, _)| file == "plug.rs").unwrap().1;
    for name in ["start", "outputs_come_back"] {
        let of = plug.split_once(&format!("    fn {name}(&mut self")).unwrap().1;
        assert!(of.lines().nth(1).unwrap().contains("door::pass()?"), "{name} asks the door before all else");
    }
}

#[test]
fn a_door_that_is_shut_lets_nothing_through() {
    door::pass().unwrap();
    door::shut();
    assert!(door::pass().unwrap_err().starts_over() && door::tell("this line is not told").unwrap_err().starts_over());
    door::open();
    door::pass().unwrap();
}
