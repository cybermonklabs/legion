//! The test program of the recorder, which the forms that both suites try start. It asks Linux by number, so elsewhere it does
//! nothing.

#[cfg(all(target_os = "linux", any(target_arch = "x86_64", target_arch = "aarch64")))]
#[path = "../../../observer/tests/programs/odd.rs"]
mod odd;

fn main() {
    #[cfg(all(target_os = "linux", any(target_arch = "x86_64", target_arch = "aarch64")))]
    odd::main();
}
