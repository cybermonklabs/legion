//! The processor of this machine, where an argument of a step asks its tool to write code for that one (`-march=native`).
//!
//! On x86 the tool asks the processor itself, by an instruction and no call of the system, so no recorder sees the question.
//! The step's identity holds the answer in its place: a store can come to a machine with another processor, and the code that
//! was written for the first one may not run there.

use incremental::{Error, Result};
use std::sync::OnceLock;

/// What of `/proc/cpuinfo` says which processor it is, on x86 and on ARM. How many there are and how fast one is now say
/// nothing of it, and the size of its cache is one of the things that `-march=native` stands for.
const FACTS: [&str; 12] = [
    "vendor_id",
    "cpu family",
    "model",
    "stepping",
    "cache size",
    "flags",
    "CPU implementer",
    "CPU architecture",
    "CPU variant",
    "CPU part",
    "CPU revision",
    "Features",
];

/// Whether one of these arguments asks for the processor of this machine: `-march`, `-mtune` or `-mcpu` with `native`, also with
/// extensions after it (`native+crypto`), or handed on to a linker (`-Wl,-plugin-opt=mcpu=native`).
pub fn is_asked_for(args: &[String]) -> bool {
    let is_native = |part: &str| {
        part.rsplit_once('=').is_some_and(|(name, value)| {
            let is_one = ["arch", "tune", "cpu"].iter().any(|end| name.ends_with(end));
            is_one && value.split('+').next() == Some("native")
        })
    };
    args.iter().any(|arg| arg.split([',', ' ']).any(is_native))
}

/// The facts of the first processor in the text of `/proc/cpuinfo`, or `None` where it says none.
fn facts(text: &str) -> Option<String> {
    let first = text.split("\n\n").next()?;
    let named = first.lines().filter_map(|line| line.split_once(':')).map(|(name, is)| (name.trim(), is.trim()));
    let facts: Vec<String> =
        named.filter(|(name, _)| FACTS.contains(name)).map(|(name, is)| format!("{name}: {is}")).collect();
    (!facts.is_empty()).then(|| facts.join("\n"))
}

/// The processor of this machine. An error where nobody can say which it is: a step that asks for it then has no identity, and
/// nothing of it is kept. It is read once, as a process stays on its machine.
pub fn of_this_machine() -> Result<String> {
    static READ: OnceLock<Option<String>> = OnceLock::new();
    let read = READ.get_or_init(|| facts(&std::fs::read_to_string("/proc/cpuinfo").ok()?));
    read.clone().ok_or_else(|| Error::new("/proc/cpuinfo does not say which processor this is, and a step asks for it"))
}

#[cfg(test)]
mod tests {
    use super::*;

    const ONE: &str = "processor\t: 0\nvendor_id\t: GenuineIntel\ncpu family\t: 6\nmodel\t\t: 143\nmodel name\t: a name\n\
                       stepping\t: 8\ncpu MHz\t\t: 2700.000\ncache size\t: 107520 KB\nflags\t\t: fpu sse2 avx512f\n";

    /// Another speed and another count are the same processor, and each fact of it alone makes another one.
    #[test]
    fn a_processor_is_what_it_can_do_and_not_how_fast_it_is_or_how_many_there_are() {
        let one = facts(ONE).unwrap();
        let two = format!("{ONE}\n{}", ONE.replace("processor\t: 0", "processor\t: 1"));
        assert_eq!(facts(&two).unwrap(), one, "two of them");
        assert_eq!(facts(&ONE.replace("2700.000", "3100.000")).unwrap(), one, "another speed");
        for (then, now) in [
            ("GenuineIntel", "AuthenticAMD"),
            ("family\t: 6", "family\t: 25"),
            ("143", "85"),
            ("stepping\t: 8", "stepping\t: 4"),
            ("107520", "33792"),
            (" avx512f", ""),
        ] {
            assert_ne!(facts(&ONE.replace(then, now)).unwrap(), one, "{then}");
        }
        let arm = "processor\t: 0\nBogoMIPS\t: 2100.00\nFeatures\t: fp asimd sve\nCPU part\t: 0xd40\n";
        assert_eq!(facts(arm).unwrap(), "Features: fp asimd sve\nCPU part: 0xd40");
        assert_eq!([facts(""), facts("processor\t: 0\n")], [None, None], "nobody can say which it is");
    }

    #[test]
    fn an_argument_that_asks_for_the_processor_is_seen() {
        let is = |arg: &str| is_asked_for(&["-O3".to_owned(), arg.to_owned()]);
        for arg in [
            "-march=native",
            "-mtune=native",
            "-mcpu=native",
            "-mcpu=native+crypto",
            "-Wl,-plugin-opt=mcpu=native",
            "-O2 -march=native",
        ] {
            assert!(is(arg), "{arg}");
        }
        for arg in ["-march=x86-64-v3", "-mtune=generic", "-DCPU=nativeish", "-DKIND=native", "native", "-Inative"] {
            assert!(!is(arg), "{arg}");
        }
    }
}
