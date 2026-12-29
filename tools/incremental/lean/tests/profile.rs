//! The profile of a run says how long each class had the thread of the engine for itself. That count begins only where the
//! program says so at its start; without that, every class reads zero and the line says nothing about where the time went.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

use serde_json::Value;
use std::process::Command;

#[test]
fn the_profile_says_how_long_each_class_had_the_thread_for_itself() {
    let mut command = Command::new(env!("CARGO_BIN_EXE_leanplug"));
    // A run without a store ends in its first moments, and the line comes all the same.
    command.arg("run").env_clear().env("INCREMENTAL_PROFILE", "1");
    for name in ["PATH", "HOME", "LANG", "TMPDIR"] {
        if let Some(value) = std::env::var_os(name) {
            command.env(name, value);
        }
    }
    let run = command.output().expect("the program runs");
    let said = String::from_utf8_lossy(&run.stderr).into_owned();
    let line = said.lines().find(|line| line.contains("\"profile\"")).unwrap_or_else(|| panic!("no line: {said}"));
    let profile: Value = serde_json::from_str(line).expect("the line is JSON");
    let classes = profile["profile"]["classes"].as_object().expect("it holds the classes");
    let own: u64 = classes.values().filter_map(|one| one["own_ns"].as_u64()).sum();
    assert!(own > 0, "no class had the thread for itself: {line}");
}
