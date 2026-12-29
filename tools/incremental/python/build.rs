//! Compiles `watch/watch.c` to a shared object for `watch_library()`. Where the target is not Linux with glibc on x86-64,
//! or the C compiler fails, the module is built without it.

use std::env;
use std::path::PathBuf;
use std::process::Command;

fn main() {
    println!("cargo::rustc-check-cfg=cfg(watch_library)");
    println!("cargo::rerun-if-changed=watch/watch.c");
    println!("cargo::rerun-if-changed=watch/cflags");
    println!("cargo::rerun-if-changed=watch/versions");
    println!("cargo::rerun-if-env-changed=CC");
    let target = |key: &str| env::var(format!("CARGO_CFG_TARGET_{key}")).unwrap_or_default();
    if target("OS") != "linux" || target("ARCH") != "x86_64" || target("ENV") != "gnu" {
        return;
    }
    let out = PathBuf::from(env::var_os("OUT_DIR").expect("cargo sets OUT_DIR")).join("watch.so");
    let flags = std::fs::read_to_string("watch/cflags").expect("watch/cflags is beside build.rs");
    let compiler = env::var("CC").unwrap_or_else(|_| "cc".to_owned());
    let built = Command::new(&compiler)
        .args(flags.split_whitespace())
        .arg("-o")
        .arg(&out)
        .arg("watch/watch.c")
        .status();
    match built {
        Ok(status) if status.success() => println!("cargo::rustc-cfg=watch_library"),
        Ok(status) => println!(
            "cargo::warning=watch/watch.c was not compiled ({compiler}: {status}): started programs are not watched"
        ),
        Err(error) => println!(
            "cargo::warning=watch/watch.c was not compiled ({compiler}: {error}): started programs are not watched"
        ),
    }
}
