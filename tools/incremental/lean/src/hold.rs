//! Places at which a test holds this program, so that it forces an order for which it would have to hope otherwise. A program that
//! is built for use has none of them: they are there with debug assertions alone.
//!
//! The variable `LEANPLUG_HOLDS` names a directory. Where it has the file `<place>.hold`, this program makes `<place>.reached`
//! there, with the number of its process, and goes on once the first one is gone.

/// The program comes to this place.
#[cfg(debug_assertions)]
pub fn at(place: &str) {
    let Some(dir) = std::env::var_os("LEANPLUG_HOLDS").map(std::path::PathBuf::from) else { return };
    let hold = dir.join(format!("{place}.hold"));
    if hold.exists() {
        // A reader that finds the file finds the number in it.
        let new = dir.join(format!("{place}.new"));
        std::fs::write(&new, std::process::id().to_string()).expect("a test gave this directory");
        std::fs::rename(new, dir.join(format!("{place}.reached"))).expect("the file is there");
        let until = std::time::Instant::now() + std::time::Duration::from_secs(60);
        while hold.exists() {
            assert!(std::time::Instant::now() < until, "nobody lets this go on: {}", hold.display());
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
    }
}

/// The program comes to this place.
#[cfg(not(debug_assertions))]
pub fn at(_: &str) {}
