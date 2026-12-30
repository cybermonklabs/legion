//! How the kernel gives `leanplug` its memory.
#![cfg(all(target_os = "linux", target_env = "gnu"))]
#![allow(missing_docs)]

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::process::Command;

/// Of each part of the heap, how large it is and whether it asks for large pages (`hg`, `Documentation/filesystems/proc.rst`).
fn heap(smaps: &str) -> Vec<(usize, bool)> {
    let mut parts = Vec::new();
    let mut size = None;
    for line in smaps.lines() {
        let mut words = line.split_whitespace();
        match words.next() {
            Some("VmFlags:") => parts.extend(size.take().map(|size| (size, words.any(|flag| flag == "hg")))),
            Some(range) if line.ends_with("[heap]") => {
                let (begin, end) = range.split_once('-').unwrap();
                let place = |text| usize::from_str_radix(text, 16).unwrap();
                size = Some(place(end) - place(begin));
            }
            _ => {}
        }
    }
    parts
}

/// Runs the program with this limit of its memory in KB. Gives how it ended with what it said, and what the kernel says of its
/// memory and of that of a process that it started: what stands in for `lakeside` copies both, and gives no project.
fn run(name: &str, limit: &str) -> (String, [Vec<(usize, bool)>; 2]) {
    let dir = std::env::temp_dir().join(format!("leanplug-memory-{name}-{}", std::process::id()));
    let _ = fs::remove_dir_all(&dir);
    fs::create_dir_all(dir.join("root")).unwrap();
    let lakeside = dir.join("lakeside");
    let copies =
        format!("cat /proc/$PPID/smaps >'{0}/ours'\ncat /proc/self/smaps >'{0}/theirs'\nexit 1\n", dir.display());
    fs::write(&lakeside, format!("#!/bin/sh\n{copies}")).unwrap();
    fs::set_permissions(&lakeside, fs::Permissions::from_mode(0o755)).unwrap();
    let mut command = Command::new("/bin/sh");
    command.args(["-c", "ulimit -v $0 && exec \"$@\"", limit, env!("CARGO_BIN_EXE_leanplug"), "run"]);
    command.arg("--store").arg(dir.join("store")).arg("--root").arg(dir.join("root"));
    let ran = command.env("LAKESIDE", &lakeside).output().unwrap();
    let said = String::from_utf8_lossy(&ran.stderr).replace(dir.to_str().unwrap(), "DIR");
    let said = format!("{}: {said}", ran.status);
    let of = |name: &str| heap(&fs::read_to_string(dir.join(name)).unwrap_or_else(|error| panic!("{error}: {said}")));
    let heaps = [of("ours"), of("theirs")];
    fs::remove_dir_all(&dir).unwrap();
    (said, heaps)
}

/// The program asks for large pages, and what it starts has the memory that it would have without it.
#[test]
fn the_program_has_its_heap_in_large_pages_and_what_it_starts_has_not() {
    let (_, [ours, theirs]) = run("large", "unlimited");
    assert!(!ours.is_empty() && !theirs.is_empty(), "{ours:?} {theirs:?}");
    // All that the program takes for a large project fits there.
    let has_room = |large: bool| ours.iter().any(|(size, asks)| *size >= 1 << 30 && *asks == large);
    // A kernel that was built without large pages says "no" to who asks for them.
    let kernel_has_them = fs::exists("/sys/kernel/mm/transparent_hugepage/enabled").unwrap();
    assert!(has_room(kernel_has_them), "large pages {kernel_has_them}: {ours:?}");
    assert!(theirs.iter().all(|(size, asks)| *size < 1 << 30 && !asks), "{theirs:?}");
}

/// With a limit on its memory that is less than the room which it wants, the program does what it does without one.
#[test]
fn a_program_with_no_room_for_such_a_heap_goes_on_without_it() {
    let ((said, [ours, _]), (free, _)) = (run("limited", "900000"), run("free", "unlimited"));
    assert_eq!(said, free);
    assert!(ours.iter().all(|(size, asks)| *size < 1 << 30 && !asks), "{ours:?}");
}
