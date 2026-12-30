//! Finds out whether a file can change here and keep its stamp, right after somebody looked at it. Some tests are about that alone.
//! Kernels from 6.13 on give such a file a finer time, and there these tests are listed as not checked.

use std::fs::{File, Metadata};
use std::os::unix::fs::{FileExt, MetadataExt};
use std::path::Path;

fn main() {
    println!("cargo::rerun-if-changed=build.rs");
    println!("cargo::rustc-check-cfg=cfg(a_change_can_keep_its_stamp)");
    let at = std::env::temp_dir().join(format!("observer-stamps-{}", std::process::id()));
    if can_keep_its_stamp(&at).unwrap_or(false) {
        println!("cargo::rustc-cfg=a_change_can_keep_its_stamp");
    }
    // Where it was never made there is nothing to remove.
    let _ = std::fs::remove_file(&at);
}

fn can_keep_its_stamp(at: &Path) -> std::io::Result<bool> {
    let file = File::create(at)?;
    let stamp = |there: Metadata| (there.mtime(), there.mtime_nsec(), there.ctime(), there.ctime_nsec());
    for time in 0..100_u8 {
        file.write_all_at(&[time], 0)?;
        let was = stamp(at.metadata()?);
        file.write_all_at(&[time + 100], 0)?;
        if stamp(at.metadata()?) == was {
            return Ok(true);
        }
    }
    Ok(false)
}
