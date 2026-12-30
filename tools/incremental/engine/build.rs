//! Names the commit of the tree from which the engine is built ([`incremental::COMMIT`]), so that a program of another tree
//! shows itself. `INCREMENTAL_COMMIT` comes first where it is set, as a tree unpacked from an archive has no history. Else it
//! is what git says, with `+dirty` where a tracked file below `tools/incremental` differs from that commit. Else `unknown`.

use std::env;
use std::process::Command;

fn main() {
    println!("cargo::rerun-if-env-changed=INCREMENTAL_COMMIT");
    // An edit of a source of the engine or of a crate that uses it can make the tree dirty.
    for sources in ["src", "../observer/src", "../lean/src", "../python/src"] {
        if std::path::Path::new(sources).is_dir() {
            println!("cargo::rerun-if-changed={sources}");
        }
    }
    let given = env::var("INCREMENTAL_COMMIT").ok().filter(|commit| !commit.trim().is_empty());
    let commit = given.or_else(from_git).unwrap_or_else(|| "unknown".to_owned());
    // Under a name of its own: cargo sets this name for the crate's tests as they are built and as they run, so the name
    // that the build was given stays what it was given, and a test can compare the two.
    println!("cargo::rustc-env=INCREMENTAL_BUILT_COMMIT={commit}");
}

/// The commit at which git's checkout is, and whether the tree of the engine and its neighbours differs from it.
fn from_git() -> Option<String> {
    let git = |args: &[&str]| {
        let out = Command::new("git").args(args).output().ok().filter(|out| out.status.success())?;
        String::from_utf8(out.stdout).ok()
    };
    // A commit, a checkout or an edit that git takes moves one of these.
    for path in ["HEAD", "logs/HEAD", "index"] {
        if let Some(at) = git(&["rev-parse", "--git-path", path]) {
            println!("cargo::rerun-if-changed={}", at.trim());
        }
    }
    let head = git(&["rev-parse", "HEAD"])?.trim().to_owned();
    let status = git(&["status", "--porcelain", "--untracked-files=no", "--", ".."]);
    let is_dirty = status.is_none_or(|status| !status.trim().is_empty());
    Some(if is_dirty { format!("{head}+dirty") } else { head })
}
