//! The program names the commit from which it was built, so that a program of another tree shows itself.

use std::process::Command;

/// `version` says the commit that the build was given, or the one that git says, maybe with `+dirty`, or `unknown`. Where the
/// tests run with `INCREMENTAL_COMMIT` set, as a build of a named commit does, it is that one. That is read here as the
/// tests run: at the build of this test the build script of the package sets the same name.
#[test]
fn the_program_names_the_commit_of_its_build() {
    let out = Command::new(env!("CARGO_BIN_EXE_incremental-engine")).arg("version").output().unwrap();
    assert!(out.status.success(), "{}", String::from_utf8_lossy(&out.stderr));
    let said = String::from_utf8(out.stdout).unwrap();
    assert_eq!(said, format!("incremental-engine {}\n", incremental::COMMIT));
    let commit = incremental::COMMIT.trim_end_matches("+dirty");
    let is_commit = commit.len() == 40 && commit.bytes().all(|byte| byte.is_ascii_hexdigit());
    assert!(is_commit || commit == "unknown", "{said}");
    if let Ok(given) = std::env::var("INCREMENTAL_COMMIT").map(|given| given.trim().to_owned())
        && !given.is_empty()
    {
        assert_eq!(incremental::COMMIT, given);
    }
}
