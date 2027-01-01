//! What a build that was killed left of its work: the directories in which its modules compiled (`<module>.<process>.<count>`), and
//! the new files that it wrote beside their places (`<output>.<process>.<count>.tmp.<ending>`). They go once no process has that
//! number. Nothing reads them, but a compile that lists the directory sees them.

use crate::project::Project;
use std::collections::BTreeSet;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Mutex, PoisonError};

/// Removes the directories in which modules of this project compiled. No module of this run has one yet.
pub fn clear_compiles(project: &Project) {
    for stages in project.libs.iter().map(|lib| &lib.stages).collect::<BTreeSet<_>>() {
        clear(&project.root, stages, |name, is_dir| is_dir.then_some(name));
    }
}

/// The path of a new file for this output, beside it, which no other file of this run has. The first time that this run writes
/// there, what ended processes left there goes.
pub fn beside(project: &Project, output: &Path, ending: &str) -> PathBuf {
    static MADE: AtomicU64 = AtomicU64::new(0);
    clear_beside(project, output);
    let count = MADE.fetch_add(1, Ordering::Relaxed);
    PathBuf::from(format!("{}.{}.{count}.tmp.{ending}", output.display(), std::process::id()))
}

fn clear_beside(project: &Project, output: &Path) {
    static CLEARED: Mutex<BTreeSet<PathBuf>> = Mutex::new(BTreeSet::new());
    let Some(dir) = output.parent() else { return };
    // All others that write there wait here, so that no file of this process is there yet.
    let mut cleared = CLEARED.lock().unwrap_or_else(PoisonError::into_inner);
    if cleared.insert(dir.to_owned()) {
        clear(&project.root, dir, |name, is_dir| Some(name.rsplit_once(".tmp.").filter(|_| !is_dir)?.0));
    }
}

/// Removes each entry of this directory which ends, as `of` gives its name, in the number of a process that has ended, and a count.
///
/// The lock of the project keeps builds of it on other machines away, whose processes have no number here. Nothing keeps those away
/// from a package outside it, so what is there stays.
fn clear(root: &Path, dir: &Path, of: fn(&str, bool) -> Option<&str>) {
    if !dir.starts_with(root) {
        return;
    }
    for entry in std::fs::read_dir(dir).into_iter().flatten().flatten() {
        let (Ok(kind), name) = (entry.file_type(), entry.file_name()) else { continue };
        if kind.is_symlink() || !name.to_str().and_then(|name| maker(of(name, kind.is_dir())?)).is_some_and(has_ended) {
            continue;
        }
        let path = entry.path();
        // What can not go now goes in a later run.
        let _ = if kind.is_dir() { std::fs::remove_dir_all(path) } else { std::fs::remove_file(path) };
    }
}

/// The number of the process in a name that ends in it and a count.
fn maker(name: &str) -> Option<u32> {
    let (name, count) = name.rsplit_once('.')?;
    count.parse::<u64>().ok()?;
    name.rsplit_once('.')?.1.parse().ok()
}

/// Whether no process has this number. Where it is that of this one, which has made nothing yet, an earlier one had it too.
fn has_ended(process: u32) -> bool {
    let Ok(number) = libc::pid_t::try_from(process) else { return false };
    // SAFETY: signal 0 only asks whether the process is there.
    let is_gone =
        unsafe { libc::kill(number, 0) } != 0 && std::io::Error::last_os_error().raw_os_error() == Some(libc::ESRCH);
    is_gone || process == std::process::id()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::project::Lib;
    use std::fs;
    use std::process::Command;

    fn names(dir: &Path) -> BTreeSet<String> {
        fs::read_dir(dir).unwrap().map(|entry| entry.unwrap().file_name().into_string().unwrap()).collect()
    }

    fn set(names: &[String]) -> BTreeSet<String> {
        names.iter().cloned().collect()
    }

    #[test]
    fn what_a_process_left_goes_once_it_has_ended() {
        let base = std::env::temp_dir().join(format!("leanplug-ended-{}", std::process::id()));
        let _ = fs::remove_dir_all(&base);
        let (root, outside) = (base.join("project"), base.join("outside"));
        let (stages, native) = (root.join("build/leanplug"), root.join("build/ir"));
        let mut lives = Command::new("sleep").arg("600").spawn().unwrap();
        let mut ended = Command::new("true").spawn().unwrap();
        ended.wait().unwrap();
        let [ended, lives_now, own] = [ended.id(), lives.id(), std::process::id()];
        let left = |process: u32| [format!("A.B.{process}.0"), format!("D.c.o.export.{process}.7.tmp.export")];
        let others = [format!("{ended}"), format!("A.{ended}.x"), "A.B".to_owned(), format!("A.{}.0", u64::MAX)];
        for dir in [&stages, &outside, &native] {
            for process in [ended, lives_now, own] {
                let [compile, file] = left(process);
                fs::create_dir_all(dir.join(compile).join("deep")).unwrap();
                fs::write(dir.join(file), "").unwrap();
            }
            for other in &others {
                fs::create_dir(dir.join(other)).unwrap();
            }
            std::os::unix::fs::symlink(&base, dir.join(format!("link.{ended}.0"))).unwrap();
        }
        let all = names(&stages);
        let libs = [&stages, &outside, &stages].map(|stages| Lib { stages: stages.clone(), ..Lib::default() });
        let mut project = Project::default();
        (project.root, project.libs) = (root, libs.to_vec());

        clear_compiles(&project);
        assert_eq!(&all - &names(&stages), set(&[left(ended)[0].clone(), left(own)[0].clone()]));
        let new = beside(&project, &native.join("D.c.o.export"), "export");
        assert_eq!(&all - &names(&native), set(&[left(ended)[1].clone(), left(own)[1].clone()]));
        // Another output there has its new file too, and the first one stays.
        fs::write(&new, "").unwrap();
        assert_ne!(beside(&project, &native.join("D.c.o.export"), "export"), new);
        assert!(new.exists());
        beside(&project, &outside.join("D.c.o.export"), "export");
        assert_eq!(names(&outside), all);

        lives.kill().unwrap();
        lives.wait().unwrap();
        clear_compiles(&project);
        assert_eq!(&all - &names(&stages), set(&[ended, lives_now, own].map(|process| left(process)[0].clone())));
        fs::remove_dir_all(&base).unwrap();
    }
}
