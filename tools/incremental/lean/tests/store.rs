//! A directory that is no store stays as it is, also where what `leanplug` keeps for the next run would come into it.
#![allow(missing_docs)]

use std::fs;
use std::process::Command;

#[test]
fn nothing_is_written_into_a_directory_that_is_no_store() {
    let dir = std::env::temp_dir().join(format!("leanplug-store-{}", std::process::id()));
    let _ = fs::remove_dir_all(&dir);
    for part in ["root", "mine"] {
        fs::create_dir_all(dir.join(part)).unwrap();
    }
    fs::write(dir.join("mine/notes.txt"), "my notes").unwrap();
    let mut command = Command::new(env!("CARGO_BIN_EXE_leanplug"));
    command.args(["run", "--store"]).arg(dir.join("mine")).arg("--root").arg(dir.join("root"));
    // It never gets as far as to need an answer of this one.
    let ran = command.env("LAKESIDE", "/bin/false").output().unwrap();
    let said = String::from_utf8_lossy(&ran.stderr).into_owned();
    let names: Vec<_> = fs::read_dir(dir.join("mine")).unwrap().map(|entry| entry.unwrap().file_name()).collect();
    fs::remove_dir_all(&dir).unwrap();
    assert_eq!(names, ["notes.txt"], "{said}");
    assert!(ran.status.code() == Some(2) && said.contains("It has notes.txt, which no engine wrote"), "{said}");
}
