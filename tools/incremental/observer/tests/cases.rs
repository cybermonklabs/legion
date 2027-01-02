//! Does a record know each input? And would these tests notice if it did not?
//!
//! Each case runs one small program under the recorder and asks the record at once. Then it changes one input and asks
//! again. The controls hide one call at a time from the recorder: at least one case must then fail, or no case rests on it.

mod common;
mod forms;
mod outside;
mod small;

use std::collections::BTreeMap;
use std::ffi::OsStr;
use std::fs;
use std::io::Write as _;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::{PermissionsExt, symlink};
use std::os::unix::net::UnixListener;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicUsize, Ordering::SeqCst};
use std::sync::{LazyLock, Mutex, PoisonError};
use std::time::{Duration, Instant};

static OBSERVE: LazyLock<&str> = LazyLock::new(|| common::program(env!("CARGO_BIN_EXE_incremental-observe")));
static ODD: LazyLock<&str> = LazyLock::new(|| common::program(env!("CARGO_BIN_EXE_odd")));

type Step = Box<dyn Fn(&Path) + Send + Sync>;

/// What must follow when the input has changed.
enum Want {
    /// The record names the change.
    Changed(String),
    /// The record says itself that something is missing, and what.
    Gap(String),
    /// The change is of no input, or there is none, so the record holds.
    Same,
}

enum Input {
    None,
    Pipe,
    File(&'static str),
}

struct Case {
    name: &'static str,
    command: Vec<String>,
    want: Want,
    setup: Option<Step>,
    during: Option<Step>,
    /// Makes the files as they were before the run, where the work leaves other ones. Then the record must hold.
    put_back: Option<Step>,
    change: Option<Step>,
    env: BTreeMap<&'static str, String>,
    env_after: BTreeMap<&'static str, String>,
    /// The work leaves files behind that were not there when it asked. `change` takes them away, and only then can the
    /// record hold.
    leaves: bool,
    /// The record has this text, or does not have it.
    has: Option<&'static str>,
    lacks: Option<&'static str>,
    input: Input,
    /// It can not run where the recorder traces, since a process has one tracer.
    traces: bool,
    /// The only way to watch for which it is so.
    by: Option<&'static str>,
    /// The recorder and the work are root, in a user namespace.
    is_root: bool,
    /// It takes the port that its words name, so only one such case can run at a time.
    takes_port: bool,
}

/// `{d}` in the words is the directory of the case.
fn case(name: &'static str, command: &[&str], want: Want) -> Case {
    let command = command.iter().map(|word| (*word).to_owned()).collect();
    let env = [("PATH", "/usr/bin:/bin"), ("HOME", "/nonexistent"), ("GIVEN", "one")];
    Case {
        name,
        command,
        want,
        setup: None,
        during: None,
        put_back: None,
        change: None,
        env: env.into_iter().map(|(name, value)| (name, value.to_owned())).collect(),
        env_after: BTreeMap::new(),
        leaves: false,
        has: None,
        lacks: None,
        input: Input::None,
        traces: false,
        by: None,
        is_root: false,
        takes_port: false,
    }
}

/// A case of the program `odd`.
fn odd(name: &'static str, way: &[&str], want: Want) -> Case {
    case(name, &[&[*ODD], way].concat(), want)
}

/// A line of the shell, in the directory of the case.
fn sh(name: &'static str, line: &str, want: Want) -> Case {
    case(name, &["/bin/sh", "-c", line], want)
}

/// The record has this text.
fn has(mut case: Case, text: &'static str) -> Case {
    case.has = Some(text);
    case
}

impl Case {
    fn setup(mut self, step: impl Fn(&Path) + Send + Sync + 'static) -> Self {
        self.setup = Some(Box::new(step));
        self
    }
    fn put_back(mut self, step: impl Fn(&Path) + Send + Sync + 'static) -> Self {
        self.put_back = Some(Box::new(step));
        self
    }
    fn during(mut self, step: impl Fn(&Path) + Send + Sync + 'static) -> Self {
        self.during = Some(Box::new(step));
        self
    }
    fn change(mut self, step: impl Fn(&Path) + Send + Sync + 'static) -> Self {
        self.change = Some(Box::new(step));
        self
    }
    fn only_by(mut self, way: &'static str) -> Self {
        self.by = Some(way);
        self
    }
    fn leaves(mut self) -> Self {
        self.leaves = true;
        self
    }
    fn takes_port(mut self) -> Self {
        self.takes_port = true;
        self
    }
}

impl From<forms::Form> for Case {
    fn from(form: forms::Form) -> Self {
        let words: Vec<&str> = form.command.iter().map(|word| if word == "{odd}" { *ODD } else { word }).collect();
        let want = match form.must {
            forms::Must::Run(says) => Want::Changed(says),
            forms::Must::Keep => Want::Same,
            forms::Must::RunAlways(says) => Want::Gap(says),
        };
        let (ready, change) = (std::sync::Arc::new(form.ready), form.change);
        let again = ready.clone();
        let mut case = case(form.name, &words, want).setup(move |d| ready(d)).change(change);
        if !form.is_unread {
            // What the work left is no input of it, and the files are as they were before it ran.
            case = case.put_back(move |d| again(d));
        }
        case.is_root = form.is_root;
        case.during = form.meanwhile.map(|step| -> Step {
            Box::new(move |d| {
                let until = Instant::now() + Duration::from_secs(10);
                while !forms::does_meanwhile(&step, d) && Instant::now() < until {
                    std::thread::sleep(Duration::from_millis(1));
                }
            })
        });
        case
    }
}

fn changed(what: &str) -> Want {
    Want::Changed(what.to_owned())
}

fn gap(what: &str) -> Want {
    Want::Gap(what.to_owned())
}

fn write(at: PathBuf, text: &str) {
    fs::create_dir_all(at.parent().unwrap()).unwrap();
    fs::write(&at, text).unwrap();
}

fn file(name: &str, text: &str) -> impl Fn(&Path) + Send + Sync + use<> {
    let (name, text) = (name.to_owned(), text.to_owned());
    move |d| write(d.join(&name), &text)
}

/// The recorder's program, which is root in a user namespace where the case says so.
fn observe(is_root: bool) -> Command {
    let Some(root) = forms::root().filter(|_| is_root) else { return Command::new(*OBSERVE) };
    let mut observe = Command::new(root[0]);
    observe.args(&root[1..]).arg(*OBSERVE);
    observe
}

fn remove(name: &'static str) -> impl Fn(&Path) + Send + Sync + 'static {
    move |d| fs::remove_file(d.join(name)).unwrap()
}

fn link(at: &'static str, to: &'static str) -> impl Fn(&Path) + Send + Sync + 'static {
    move |d| {
        let _ = fs::remove_file(d.join(at));
        symlink(to.replace("{d}", d.to_str().unwrap()), d.join(at)).unwrap();
    }
}

fn both(one: impl Fn(&Path) + Send + Sync + 'static, two: impl Fn(&Path) + Send + Sync + 'static) -> Step {
    Box::new(move |d| {
        one(d);
        two(d);
    })
}

/// Another process writes the program: while this one has it open to write, a child that another thread starts has it open
/// too, and nothing can run it.
fn program(name: &'static str, text: &'static str) -> impl Fn(&Path) + Send + Sync + 'static {
    move |d| {
        fs::create_dir_all(d.join(name).parent().unwrap()).unwrap();
        forms::program(&d.join(name), &text.replace("{d}", d.to_str().unwrap()));
    }
}

/// What a case needs alive while it runs, by its directory: a server that answers, a lock, a socket that holds an
/// address. It is let go when the case has ended, since the control runs all cases more than a hundred times and a
/// process may have 1024 files open. What a list of cases needs for all its time is here by the empty path.
static HELD: Mutex<BTreeMap<PathBuf, Vec<Box<dyn std::any::Any + Send>>>> = Mutex::new(BTreeMap::new());

fn hold<T: Send + 'static>(d: &Path, what: T) {
    HELD.lock().unwrap().entry(d.to_owned()).or_default().push(Box::new(what));
}

/// A Unix server in this directory that takes each call and closes it.
fn serve(d: &Path) {
    struct Serves(UnixListener);
    impl Drop for Serves {
        fn drop(&mut self) {
            // The thread waits for a call, and closing one of two descriptors would not wake it.
            unsafe { libc::shutdown(std::os::fd::AsRawFd::as_raw_fd(&self.0), libc::SHUT_RDWR) };
        }
    }
    let server = UnixListener::bind(d.join("sock")).unwrap();
    hold(d, Serves(server.try_clone().unwrap()));
    std::thread::spawn(move || while server.accept().is_ok() {});
}

/// A socket of this test process that holds a UDP address, so that the work can send to somebody that is not itself.
fn udp() -> &'static std::net::UdpSocket {
    static UDP: std::sync::OnceLock<std::net::UdpSocket> = std::sync::OnceLock::new();
    UDP.get_or_init(|| std::net::UdpSocket::bind("127.0.0.1:0").unwrap())
}

fn listen(at: &str) -> std::net::SocketAddr {
    let server = std::net::TcpListener::bind(at).unwrap();
    let address = server.local_addr().unwrap();
    std::thread::spawn(move || while server.accept().is_ok() {});
    address
}

/// Does this once the work says that it is ready for it, with a file.
fn once_ready(step: impl Fn(&Path) + Send + Sync + 'static) -> impl Fn(&Path) + Send + Sync + 'static {
    move |d| {
        let until = Instant::now() + Duration::from_secs(20);
        while !d.join("ready").exists() && Instant::now() < until {
            std::thread::sleep(Duration::from_millis(1));
        }
        step(d);
    }
}

fn cases() -> Vec<Case> {
    let me = std::process::id().to_string();
    let old = || file("a", "old");
    let new = || file("a", "new");
    let (tcp, free, again) =
        (listen("127.0.0.1:0").to_string(), common::free().to_string(), common::free().to_string());
    let udp = udp().local_addr().unwrap().to_string();
    let long = format!("{}/{}", "n".repeat(200), "m".repeat(200));
    let on_path = |mut case: Case| {
        case.command = vec![(*ODD).to_owned(), "exec".to_owned(), "tool".to_owned()];
        case.env.insert("PATH", "{d}/p1:{d}/p2".to_owned());
        case
    };
    let with_env = |mut case: Case, name, value: &str| {
        case.env_after.insert(name, value.to_owned());
        case
    };
    let mut all = vec![
        // The five kinds of input, in their plain form.
        odd("a file read", &["read", "{d}/a"], changed("file a")).setup(old()).change(new()),
        odd("a file read, same size", &["read", "{d}/a"], changed("file a")).setup(old()).change(file("a", "dlo")),
        odd("a file read, same size, its time put back", &["read", "{d}/a"], changed("file a")).setup(old()).change(
            |d| {
                let time = fs::metadata(d.join("a")).unwrap().modified().unwrap();
                write(d.join("a"), "dlo");
                fs::File::options().write(true).open(d.join("a")).unwrap().set_modified(time).unwrap();
            },
        ),
        odd("a file looked for and absent", &["read", "{d}/a"], changed("file a: was nothing")).change(old()),
        odd("a directory entry added", &["list", "{d}/s"], changed("names in s"))
            .setup(file("s/a", "old"))
            .change(file("s/b", "old")),
        odd("a directory entry removed", &["list", "{d}/s"], changed("names in s"))
            .setup(file("s/a", "old"))
            .change(remove("s/a")),
        with_env(odd("a variable changed", &["var", "GIVEN"], changed("variable GIVEN")), "GIVEN", "two"),
        with_env(
            odd("a variable that was not set", &["var", "NOT_GIVEN"], changed("variable NOT_GIVEN: was nothing")),
            "NOT_GIVEN",
            "1",
        ),
        on_path(case("a program on PATH replaced", &[], changed("file p2/tool")))
            .setup(program("p2/tool", "#!/bin/sh\necho old"))
            .change(program("p2/tool", "#!/bin/sh\necho new")),
        on_path(case("a program put earlier on PATH", &[], changed("file p1/tool: was nothing")))
            .setup(program("p2/tool", "#!/bin/sh\necho old"))
            .change(program("p1/tool", "#!/bin/sh\necho new")),
        // Other ways to the same inputs.
        odd("a file through a link", &["read", "{d}/l"], changed("file l"))
            .setup(both(old(), link("l", "{d}/a")))
            .change(new()),
        odd("a link that points elsewhere", &["read", "{d}/l"], changed("file l"))
            .setup(both(both(old(), file("b", "other")), link("l", "{d}/a")))
            .change(link("l", "{d}/b")),
        odd("a link read as a link", &["link", "{d}/l"], changed("link l"))
            .setup(link("l", "a"))
            .change(link("l", "b")),
        odd("a file through a linked directory", &["read", "{d}/l/a"], changed("file l/a"))
            .setup(both(file("s/a", "old"), link("l", "{d}/s")))
            .change(file("s/a", "new")),
        odd("whether a file may be run", &["look", "{d}/a"], changed("file a"))
            .setup(old())
            .change(|d| fs::set_permissions(d.join("a"), fs::Permissions::from_mode(0o755)).unwrap()),
        odd("a relative path", &["read", "s/../a"], changed("file s/../a"))
            .setup(both(old(), file("s/x", "")))
            .change(new()),
        odd("a relative path after chdir", &["chdir", "{d}/s", "a"], changed("file s/a"))
            .setup(file("s/a", "old"))
            .change(file("s/a", "new")),
        odd("a relative path after fchdir", &["fchdir", "{d}/s", "a"], changed("file s/a"))
            .setup(file("s/a", "old"))
            .change(file("s/a", "new")),
        odd("openat below a descriptor", &["openat", "{d}/s", "a"], changed("file s/a"))
            .setup(file("s/a", "old"))
            .change(file("s/a", "new")),
        odd("openat2", &["openat2", "{d}/a"], changed("file a")).setup(old()).change(new()),
        odd("O_PATH, then opened again by descriptor", &["reopen", "{d}/a"], changed("file a"))
            .setup(old())
            .change(new()),
        odd("a path below /proc/self/root", &["read", "/proc/self/root{d}/a"], changed("file a"))
            .setup(old())
            .change(new()),
        odd("a path below /proc/self/cwd", &["read", "/proc/self/cwd/a"], changed("file a")).setup(old()).change(new()),
        odd(
            "its own directory, by the root and then the directory",
            &["read", "/proc/self/root/proc/self/cwd/a"],
            changed("file a"),
        )
        .setup(old())
        .change(new()),
        odd(
            "its own directory, by the root, twice",
            &["read", "/proc/self/root/proc/self/root/proc/self/cwd/a"],
            changed("file a"),
        )
        .setup(old())
        .change(new()),
        odd(
            "its own directory, from another directory of /proc",
            &["read", "/proc/sys/../self/cwd/a"],
            changed("file a"),
        )
        .setup(old())
        .change(new()),
        odd(
            "its own directory, from the descriptors of a process",
            &["read", "/proc/self/fd/../cwd/a"],
            changed("file a"),
        )
        .setup(old())
        .change(new()),
        odd("its own directory, from /dev/fd", &["read", "/dev/fd/../cwd/a"], changed("file a"))
            .setup(old())
            .change(new()),
        odd(
            "its own directory, from the threads of a process",
            &["read", "/proc/self/task/../cwd/a"],
            changed("file a"),
        )
        .setup(old())
        .change(new()),
        odd("its own directory, from the process itself", &["read", "/proc/self/../self/cwd/a"], changed("file a"))
            .setup(old())
            .change(new()),
        odd("its own directory, from its thread", &["read", "/proc/thread-self/../../cwd/a"], changed("file a"))
            .setup(old())
            .change(new()),
        odd(
            "its own directory, by the root and then /dev/fd",
            &["read", "/proc/self/root/dev/fd/../cwd/a"],
            changed("file a"),
        )
        .setup(old())
        .change(new()),
        case(
            "standard input, by the root",
            &["/bin/sh", "-c", "exec <{d}/a; read x </proc/self/root/dev/stdin; echo $x"],
            changed("file a"),
        )
        .setup(old())
        .change(new()),
        case(
            "a descriptor, by the root",
            &["/bin/sh", "-c", "exec 7<{d}/a; read x </proc/self/root/dev/fd/7; echo $x"],
            changed("file a"),
        )
        .setup(old())
        .change(new()),
        case("a path below /dev/fd", &["/bin/sh", "-c", "exec 7<{d}/a; read x </dev/fd/7; echo $x"], changed("file a"))
            .setup(old())
            .change(new()),
        odd("a read by another thread", &["thread", "{d}/a"], changed("file a")).setup(old()).change(new()),
        odd("a path at the end of its memory", &["edge", "{d}/a"], changed("file a")).setup(old()).change(new()),
        odd("a long path", &["read", &format!("{{d}}/{long}")], changed(&format!("file {long}")))
            .setup(file(&long, "old"))
            .change(file(&long, "new")),
        case("the interpreter of a script", &["{d}/s"], changed("file i"))
            .setup(both(program("i", "#!/bin/sh\necho old"), program("s", "#!{d}/i\n")))
            .change(program("i", "#!/bin/sh\necho new")),
        odd("a program run by descriptor", &["fexec", "/usr/bin/true"], Want::Same),
        odd("a read in a user namespace", &["userns", "{d}/a"], changed("file a")).setup(old()).change(new()),
        has(case("the loader and the libraries of a program", &["/usr/bin/true"], Want::Same), "/ld-linux"),
        // What the work does itself is no input, and does not hide one.
        odd("its own temporary file", &["own-temp", "{d}/t"], Want::Same).change(remove("t")).leaves(),
        odd("a file it makes only if absent", &["make", "{d}/t"], changed("file t: was nothing")).leaves(),
        odd("read, then written: the old content counts", &["read-then-write", "{d}/a"], Want::Same)
            .setup(old())
            .change(old())
            .leaves(),
        odd("read, then written: the new content does not", &["read-then-write", "{d}/a"], changed("file a"))
            .setup(old())
            .leaves(),
        odd("read, then written by another name", &["write-by-link", "{d}/a", "{d}/b"], Want::Same)
            .setup(both(old(), |d| fs::hard_link(d.join("a"), d.join("b")).unwrap()))
            .change(old())
            .leaves(),
        odd("appended to", &["append", "{d}/a"], Want::Same).setup(old()).change(old()).leaves(),
        odd("an input under a new name", &["rename-then-read", "{d}/a", "{d}/b"], changed("file a"))
            .setup(old())
            .change(both(new(), remove("b")))
            .leaves(),
        odd("an input under a second name", &["link-then-read", "{d}/a", "{d}/b"], changed("file a"))
            .setup(old())
            .change(both(remove("b"), new()))
            .leaves(),
        odd("an input under a second name, unchanged", &["link-then-read", "{d}/a", "{d}/b"], Want::Same)
            .setup(old())
            .change(remove("b"))
            .leaves(),
        odd("an input through a link it made", &["symlink-then-read", "{d}/a", "{d}/l"], changed("file a"))
            .setup(old())
            .change(both(new(), remove("l")))
            .leaves(),
        odd(
            "an input through a link it made and moved",
            &["moved-symlink", "{d}/a", "{d}/x", "{d}/y"],
            changed("file a"),
        )
        .setup(old())
        .change(both(new(), |d| fs::remove_dir_all(d.join("y")).unwrap()))
        .leaves(),
        odd("a listing with its own file in it", &["list-with-own", "{d}/s"], changed("names in s"))
            .setup(file("s/a", "old"))
            .change(both(remove("s/own"), file("s/b", "old")))
            .leaves(),
        odd("a listing with its own file in it, unchanged", &["list-with-own", "{d}/s"], Want::Same)
            .setup(file("s/a", "old"))
            .change(remove("s/own"))
            .leaves(),
        odd("a directory entry that the work took away itself", &["list-then-take", "{d}/s"], changed("file s/a"))
            .setup(both(file("s/a", "old"), file("s/b", "old")))
            .leaves(),
        odd("listed again after it took something away, and that is back", &["list-take-list", "{d}/s"], Want::Same)
            .setup(both(file("s/a", "old"), file("s/b", "old")))
            .change(file("s/a", "old"))
            .leaves(),
        odd("read, then deleted: the content counts", &["read-then-unlink", "{d}/a"], Want::Same)
            .setup(old())
            .change(old())
            .leaves(),
        odd("a file it did not use", &["read", "{d}/a"], Want::Same)
            .setup(both(old(), file("b", "old")))
            .change(file("b", "new")),
        // A look with no read.
        odd("a look by statx", &["statx", "{d}/a"], changed("file a")).setup(old()).change(file("a", "longer")),
        odd("a look, then another content of the same size", &["look", "{d}/a"], changed("file a"))
            .setup(old())
            .change(file("a", "dlo")),
        odd("the same, by its link", &["link", "{d}/a"], changed("file a")).setup(old()).change(file("a", "dlo")),
        // What comes from outside the files is a gap.
        odd("an outsider changes a file during the run", &["slow-read", "{d}/a"], gap("moved: a"))
            .setup(old())
            .during(once_ready(new())),
        odd(
            "what the kernel makes up changes during the run",
            &["slow-read", "/proc/sys/kernel/random/uuid"],
            gap("moved: /proc/sys/kernel/random/uuid"),
        ),
        odd("a TCP server outside", &["tcp", &tcp], gap(&format!("network: {tcp}"))),
        odd("a UDP server outside", &["udp", &udp], gap(&format!("network: {udp}"))),
        odd("a TCP server of its own", &["tcp-own"], Want::Same),
        odd("its own server on a port that the kernel picked", &["port-closed"], Want::Same),
        odd("a UDP server of its own", &["udp-own"], Want::Same),
        odd("a Unix server of its own", &["unix-own", "{d}/sock"], Want::Same).change(remove("sock")).leaves(),
        odd("a Unix socket outside", &["unix", "{d}/sock"], gap("network: unix sock")).setup(serve),
        odd("a Unix socket that is absent", &["unix", "{d}/sock"], changed("file sock: was nothing")).change(serve),
        odd("a port where nobody listens", &["tcp", &free], gap(&format!("network: {free}: nobody listens"))),
        odd("a stranger on a port that was the work's own", &["port-again", &again], gap(&format!("network: {again}")))
            .during({
                let again = again.clone();
                // Its own server there has closed by then.
                once_ready(move |d| hold(d, std::net::TcpListener::bind(&again).unwrap()))
            })
            .takes_port(),
        odd("a try for a lock", &["lock-try", "{d}/l"], gap("lock: l")).setup(file("l", "")),
        odd("a try for a lock that a stranger holds", &["lock-try", "{d}/l"], gap("lock: l")).setup(|d| {
            let held = fs::File::create(d.join("l")).unwrap();
            held.lock().unwrap();
            hold(d, held);
        }),
        odd("a try for a lock, by fcntl", &["setlk", "{d}/l"], gap("lock: l")).setup(file("l", "")),
        odd("a lock that waits", &["lock-wait", "{d}/l"], Want::Same).setup(file("l", "")),
        odd("a try for a lock of its own", &["lock-try", "{d}/l"], Want::Same).change(remove("l")).leaves(),
        has(odd("the working directory", &["cwd"], Want::Same), r#"{"file":"."}"#),
        has(odd("the network interfaces, by ioctl", &["interfaces"], Want::Same), r#"{"host":"interfaces"}"#),
        has(odd("the network interfaces, by netlink", &["getifaddrs"], Want::Same), r#"{"host":"interfaces"}"#),
        odd("the same with no address", &["netlink-send", "links"], gap("host: what it asks over netlink: nobody saw")),
        odd("the routes of the network", &["netlink"], gap("host: a question about the network")),
        odd("the same in a list of messages", &["netlink-list"], gap("host: a question about the network")),
        odd("the routes with no address", &["netlink-send"], gap("host: what it asks over netlink: nobody saw")),
        odd(
            "the routes over another socket",
            &["netlink-other-one"],
            gap("host: what it asks over netlink: nobody saw"),
        ),
        odd(
            "the routes, with an option",
            &["netlink-option"],
            gap("host: what it asks over netlink: it asks in a way"),
        ),
        odd("the routes, connected", &["netlink-connected"], gap("host: what it asks over netlink: it asks in a way")),
        odd(
            "the routes by another program",
            &["netlink-exec"],
            gap("host: what it asks over netlink: it has a socket"),
        ),
        odd(
            "the routes behind another question",
            &["netlink-two"],
            gap("host: the work sets how the machine is: several"),
        ),
        odd("a question to no kernel", &["netlink-elsewhere"], gap("host: a question about the network")),
        odd("the name of a wireless network", &["wireless"], gap("host: a question about the network, ioctl 0x8b01")),
        odd("a raw socket", &["raw-socket"], gap("network: a raw socket")),
        odd(
            "the machine gets a name",
            &["machine", "sethostname"],
            gap("host: the work sets how the machine is: its name"),
        ),
        odd(
            "the machine gets a domain",
            &["machine", "setdomainname"],
            gap("host: the work sets how the machine is: its name"),
        ),
        odd(
            "a setting of the kernel",
            &["machine", "setting"],
            gap("host: the work sets how the machine is: /proc/sys/"),
        ),
        odd("news of the kernel about the network", &["netlink-news"], gap("host: what the kernel tells")),
        odd("a netlink socket of another kind", &["netlink-other"], gap("network: a socket of the family 16")),
        odd("hold of another process", &["attach", &me], gap("process: it takes hold")),
        odd("the memory of another process", &["vm-read", &me, "4096"], gap("process: it takes hold")),
        odd("another process in /proc", &["read", &format!("/proc/{me}/cmdline")], gap("process: it reads cmdline")),
        odd("whether another process lives", &["alive", &me], gap("process: it asks for a process")),
        case("a program with rights of its own", &["{d}/t"], gap("without the rights")).setup(|d| {
            let line = "cp /usr/bin/true \"$1\" && chmod 4755 \"$1\"";
            assert!(Command::new("/bin/sh").args(["-c", line, "sh"]).arg(d.join("t")).status().unwrap().success());
        }),
        odd("a path that is not UTF-8", &["look-ff", "{d}"], gap("name: ")),
        odd("a path that is not UTF-8, in a directory of its own", &["own-ff", "{d}/t"], Want::Same),
        odd("a link of its own to a path that is not UTF-8", &["own-link-ff", "{d}/t", "{d}"], gap("name: "))
            .setup(|d| fs::write(d.join(OsStr::from_bytes(b"\xff")), "old").unwrap()),
        odd("the same, and nothing is there", &["own-link-ff", "{d}/t", "{d}"], gap("name: ")),
        // The kernel seems to have none, so the program reads the file in the plain way.
        odd("a file by a program that would like io_uring", &["uring-or-read", "{d}/a"], changed("file a"))
            .setup(old())
            .change(new()),
        odd("a file by a 32-bit call", &["int80", "{d}/a"], gap("32-bit")).setup(old()),
        odd("shared memory of the system", &["shm"], gap("call: call 29")),
        odd("the free space of a disk", &["statfs", "{d}"], gap("how much space is free")),
        odd("the free space of what the kernel makes up", &["statfs", "/sys"], Want::Same),
        odd("the free space where nothing is", &["statfs", "{d}/a"], changed("file a: was nothing")).change(old()),
        has(
            odd("the free space of a disk, by descriptor", &["fstatfs", "{d}"], Want::Same),
            "through an open file (`fstatfs`)",
        ),
        odd("a file handle", &["handle", "{d}/a"], gap("call: call 303")).setup(old()),
        odd("a program run from memory", &["memfd-exec"], gap("program: ")),
        odd("a mount of its own", &["mount", "{d}/s", "{d}/t"], gap("namespace: "))
            .setup(both(file("s/x", "old"), file("t/x", "old"))),
        odd("a process that closes its memory", &["closed", "{d}/a"], gap("process: ")).setup(old()),
        odd("a process that outlives the work", &["left"], gap("still running")),
        has(odd("the name of the kernel", &["uname"], Want::Same), r#"{"host":"uname"}"#),
        has(odd("how many processors it may use", &["cpus"], Want::Same), r#"{"host":"cpus"}"#),
        has(odd("how much memory there is", &["memory"], Want::Same), r#"{"host":"memory"}"#),
        // Known limits. The record says so in `never_seen`.
        odd("only the time of a file", &["look", "{d}/a"], Want::Same).setup(old()).change(|d| {
            fs::File::open(d.join("a")).unwrap().set_modified(std::time::UNIX_EPOCH).unwrap();
        }),
        has(case("the clock", &["/bin/date", "+%N"], Want::Same), "the clock"),
    ];
    // Each call that the recorder reads, made as this very call.
    for call in ["open", "openat", "stat", "lstat", "newfstatat"] {
        all.push(odd("a file by one call", &["raw", call, "{d}/a"], changed("file a")).setup(old()).change(new()));
    }
    // These tell nothing of what the file holds.
    for call in ["access", "faccessat2", "inotify_add_watch"] {
        let asks = |want| odd("whether a file is there", &["raw", call, "{d}/a"], want).setup(old());
        all.push(asks(changed("link a")).change(remove("a")));
        all.push(asks(Want::Same).change(new()));
    }
    for call in ["fanotify_mark", "F_NOTIFY"] {
        all.push(odd(
            "who wants to hear of each open",
            &["tries", call, "{d}"],
            gap(&format!("{call}: the work hears of")),
        ));
    }
    for call in ["readlink", "readlinkat"] {
        let step = odd("a link by one call", &["raw", call, "{d}/l"], changed("link l"));
        all.push(step.setup(link("l", "a")).change(link("l", "b")));
    }
    let list = odd("a listing by the old call", &["raw", "getdents", "{d}/s"], changed("names in s"));
    all.push(list.setup(file("s/a", "old")).change(file("s/b", "old")));
    let into = odd("a directory that the work goes into", &["raw", "chdir", "{d}/s"], Want::Same);
    all.push(has(into.setup(file("s/a", "old")), r#"{"file":"s"}"#));
    let script = odd("a script by execveat", &["raw", "execveat", "{d}/s"], changed("file s"));
    all.push(script.setup(program("s", "#!/bin/sh\necho old")).change(program("s", "#!/bin/sh\necho new")));
    let marked = || {
        both(old(), |d: &Path| {
            let set = Command::new(*ODD).args(["raw", "setxattr"]).arg(d.join("a")).output().unwrap();
            assert!(set.status.success(), "{set:?}");
        })
    };
    for call in ["lgetxattr", "listxattr", "llistxattr", "flistxattr"] {
        all.push(odd("an attribute by one call", &["raw", call, "{d}/a"], gap("attribute: ")).setup(marked()));
    }
    all.push(odd("an extended attribute", &["xattr", "{d}/a"], gap("attribute: ")).setup(marked()));
    all.push(odd("an extended attribute of a descriptor", &["fxattr", "{d}/a"], gap("attribute: ")).setup(marked()));
    all.push(has(
        odd("a file that has no attribute", &["xattr", "{d}/a"], Want::Same).setup(old()),
        "extended attribute",
    ));
    for call in ["creat", "mkdir", "mkdirat", "mknod", "mknodat", "symlink", "symlinkat"] {
        let make = odd("something made by one call", &["raw", call, "{d}/t", "to"], Want::Same).leaves();
        all.push(make.change(|d| fs::remove_file(d.join("t")).or_else(|_| fs::remove_dir(d.join("t"))).unwrap()));
    }
    for call in ["link", "linkat"] {
        let make = odd("a second name made by one call", &["raw", call, "{d}/t", "{d}/a"], Want::Same).leaves();
        all.push(make.setup(old()).change(remove("t")));
    }
    for call in ["rename", "renameat", "renameat2"] {
        let make = odd("a new name made by one call", &["raw", call, "{d}/t", "{d}/a"], Want::Same).leaves();
        all.push(make.setup(old()).change(|d| fs::rename(d.join("t"), d.join("a")).unwrap()));
    }
    for call in ["unlink", "unlinkat", "truncate"] {
        let step = odd("content changed by one call", &["raw", call, "{d}/a"], Want::Same).leaves();
        all.push(step.setup(old()).change(old()));
    }
    let step = odd("a directory taken away", &["raw", "rmdir", "{d}/s", "unread"], Want::Same).leaves();
    all.push(step.setup(|d| fs::create_dir(d.join("s")).unwrap()).change(|d| fs::create_dir(d.join("s")).unwrap()));
    for call in ["chmod", "fchmodat", "fchmodat2"] {
        let step = odd("a mode changed by one call", &["raw", call, "{d}/a"], Want::Same).leaves();
        let back = |d: &Path| fs::set_permissions(d.join("a"), fs::Permissions::from_mode(0o644)).unwrap();
        all.push(step.setup(both(old(), back)).change(back));
    }
    for call in ["chown", "lchown", "fchownat", "utime", "utimes", "futimesat", "utimensat", "setxattr", "lsetxattr"] {
        all.push(odd("something else changed by one call", &["raw", call, "{d}/a"], Want::Same).setup(old()));
    }
    for call in ["removexattr", "lremovexattr"] {
        let step = odd("an attribute taken away by one call", &["raw", call, "{d}/a"], Want::Same);
        all.push(step.setup(both(old(), |d| {
            let set = Command::new(*ODD).args(["raw", "setxattr"]).arg(d.join("a")).output().unwrap();
            assert!(set.status.success(), "{set:?}");
        })));
    }
    // Its times say that nobody else moved a directory for a while. Where the work changes them, they do not.
    for call in ["fchmod", "fchown", "futimens", "fsetxattr", "fremovexattr"] {
        let step = odd("a directory changed through a descriptor", &["holds-directory", call, "{d}/s"], Want::Same);
        all.push(step.setup(|d| {
            write(d.join("s/x"), "");
            let set = Command::new(*ODD).args(["raw", "setxattr"]).arg(d.join("s")).arg("unread").output().unwrap();
            assert!(set.status.success(), "{set:?}");
        }));
    }
    // A container can refuse a real mount, also in a user namespace of the work's own.
    for call in
        ["mount", "umount2", "pivot_root", "move_mount", "fsmount", "open_tree", "mount_setattr", "fspick", "setns"]
    {
        all.push(odd("a try to change where a path leads", &["try", call], gap("namespace: ")));
    }
    all.push(odd("a try to record under the recorder", &["try", "seccomp"], gap("call: seccomp: ")));
    for call in ["sendmsg", "sendmmsg"] {
        all.push(odd("a datagram in a list", &[call, &udp], gap(&format!("network: {udp}"))));
    }
    all.push(odd("a server that no bind named", &["listen-only"], Want::Same));
    let four = common::free().to_string();
    let words = [four.replace("127.0.0.1:", "six="), format!("to={four}")];
    let nobody = gap(&format!("network: {four}: nobody listens"));
    let on_six = "nobody on its own port, which it has for IPv6 alone";
    all.push(odd(on_six, &["net", &words[0], &words[1]], nobody).takes_port());
    all.push(odd("another root", &["chroot", "{d}/s"], gap("namespace: ")).setup(file("s/x", "old")));
    all.push(odd("a write into another process", &["vm-write", &me, "4096"], gap("process: it takes hold")));
    all.push(odd(
        "a hold on another process by number",
        &["raw", "pidfd_open", &me],
        gap("process: it asks for a process"),
    ));
    let tables = [forms::rights::forms(), forms::meanwhile::forms(), forms::open::forms(), forms::starts::forms()];
    all.extend(tables.into_iter().flatten().map(Case::from));
    all.extend(small::cases());
    all.extend(outside::cases());
    let mut own_net = odd(
        "a server of its own, in a network of its own",
        &["netns-own"],
        gap("host: unshare: it went into a network"),
    );
    own_net.lacks = Some("network: ");
    let mut pipe = odd("a pipe on standard input", &["fd", "0"], gap("descriptor 0"));
    pipe.input = Input::Pipe;
    let mut input = odd("a file on standard input", &["fd", "0"], changed("file a")).setup(old()).change(new());
    input.input = Input::File("a");
    all.extend([own_net, pipe, input]);
    all.push(
        case("a FIFO", &["/bin/sh", "-c", "test -p {d}/p; read x < {d}/p; echo $x"], gap("device: p"))
            .setup(|d| assert!(Command::new("/usr/bin/mkfifo").arg(d.join("p")).status().unwrap().success()))
            .during(|d| fs::write(d.join("p"), "x\n").unwrap()),
    );
    let race = odd("a look at the moment that another thread makes the file, 4000 times", &["race", "{d}"], Want::Same);
    let starved =
        odd("a look while a thread that hardly gets the processor makes the file", &["starved", "{d}"], Want::Same);
    for one in [race, starved] {
        let empty = |d: &Path| fs::read_dir(d).unwrap().for_each(|one| fs::remove_file(one.unwrap().path()).unwrap());
        all.push(one.leaves().change(empty));
    }
    let many = |d: &Path| {
        for one in 0..1600 {
            write(d.join(format!("s/f{}-{}-{}", one / 200, one / 50 % 4, one % 50)), "old");
        }
    };
    all.push(
        odd("32 threads of 8 processes at once: a file", &["many", "{d}/s"], changed("file s/f7-3-49"))
            .setup(many)
            .change(file("s/f7-3-49", "new")),
    );
    all.push(
        odd(
            "32 threads of 8 processes at once: an absence",
            &["many", "{d}/s"],
            changed("file s/no0-0-0: was nothing"),
        )
        .setup(many)
        .change(file("s/no0-0-0", "new")),
    );
    // The Go runtime asks for each process that it starts, and for its own, by number.
    all.push(odd("its own process and its own child by number", &["pidfd-own"], Want::Same));
    // Each of them asks at its start how much memory is free. `bun` also lists each directory above the one that it starts in,
    // and the other cases make names above this one.
    for (name, runtime) in [("node", "/usr/local/bin/node"), ("bun", "/usr/local/bin/bun")] {
        if Path::new(runtime).exists() {
            all.push(case(name, &["/bin/sh", "-c", "cd /usr && exec \"$0\" -e 1", runtime], Want::Same));
        }
    }
    if Path::new("/usr/bin/strace").exists() {
        let line = ["/usr/bin/strace", "-f", "-o", "/dev/null", *ODD, "read", "{d}/a"];
        let mut strace = case("a read under strace", &line, changed("file a")).setup(old()).change(new());
        strace.traces = true;
        all.push(strace);
    }
    all
}

/// How a case ended.
enum End {
    Good,
    /// The kernel refused the way itself, so there is nothing to see.
    Refused(String),
    Bad(String),
}

fn check(case: &Case, record: &Path, d: &Path, env: &BTreeMap<&str, String>) -> (i32, String) {
    let mut asks = observe(case.is_root);
    let asked = asks.arg("check").arg(record).env_clear().envs(env).current_dir(d).output().unwrap();
    (asked.status.code().unwrap_or(-1), String::from_utf8_lossy(&asked.stdout).into_owned())
}

fn run(case: &Case, way: &str, blind: Option<i64>) -> End {
    static NEXT: AtomicUsize = AtomicUsize::new(0);
    static PORT: Mutex<()> = Mutex::new(());
    // Until what the case holds is given back.
    let _port = case.takes_port.then(|| PORT.lock().unwrap_or_else(PoisonError::into_inner));
    let name = format!("observer-case-{}-{}", std::process::id(), NEXT.fetch_add(1, SeqCst));
    let d = std::env::temp_dir().canonicalize().unwrap().join(name);
    fs::create_dir_all(&d).unwrap();
    let record = d.with_extension("json");
    let end = run_in(case, way, blind, &d, &record);
    HELD.lock().unwrap().remove(&d);
    forms::take_all(&d);
    let _ = fs::remove_file(&record);
    end
}

fn run_in(case: &Case, way: &str, blind: Option<i64>, d: &Path, record: &Path) -> End {
    let here = |text: &str| text.replace("{d}", d.to_str().unwrap());
    if case.is_root && forms::root().is_none() {
        return End::Refused("no user namespace".to_owned());
    }
    if let Some(setup) = &case.setup {
        setup(d);
    }
    // Older than one tick of the clock, so that the recorder goes by the stamp.
    std::thread::sleep(Duration::from_millis(30));
    let env: BTreeMap<&str, String> = case.env.iter().map(|(name, value)| (*name, here(value))).collect();
    let mut work = observe(case.is_root);
    work.args(["run", "--by", way, "-o"]).arg(record).env_clear().envs(&env).current_dir(d);
    for name in ["PATH", "HOME", "GIVEN", "NOT_GIVEN"] {
        work.args(["--variable", name]);
    }
    if let Some(call) = blind {
        work.args(["--blind", &call.to_string()]);
    }
    work.arg("--").args(case.command.iter().map(|word| here(word)));
    work.stdin(match case.input {
        Input::None => Stdio::null(),
        Input::Pipe => Stdio::piped(),
        Input::File(name) => fs::File::open(d.join(name)).unwrap().into(),
    });
    // Its output goes to a file: a process that lives on would hold a pipe open.
    let said = d.with_extension("said");
    let out = fs::File::create(&said).unwrap();
    let mut work = work.stdout(out.try_clone().unwrap()).stderr(out).spawn().unwrap();
    drop(work.stdin.take());
    if let Some(during) = &case.during {
        during(d);
    }
    let until = Instant::now() + Duration::from_secs(30);
    let ended = loop {
        if let Some(ended) = work.try_wait().unwrap() {
            break ended.code();
        }
        if Instant::now() > until {
            let _ = work.kill();
            let _ = work.wait();
            break None;
        }
        std::thread::sleep(Duration::from_millis(2));
    };
    let printed = fs::read_to_string(&said).unwrap_or_default();
    let _ = fs::remove_file(&said);
    match ended {
        None => return End::Bad("it hung".to_owned()),
        Some(3) => return End::Refused(printed.trim().to_owned()),
        _ => {}
    }
    let Ok(text) = fs::read_to_string(record) else { return End::Bad(format!("it left no record: {printed}")) };
    if let Some(put_back) = &case.put_back {
        put_back(d);
    }
    let before = check(case, record, d, &env);
    if let Some(change) = &case.change {
        change(d);
    }
    let mut env = env;
    env.extend(case.env_after.iter().map(|(name, value)| (*name, value.clone())));
    let after = check(case, record, d, &env);
    let at_once = case.leaves || before.0 == 0;
    let is_good = match &case.want {
        Want::Changed(what) => at_once && after.0 == 10 && after.1.contains(&here(what)),
        Want::Gap(what) => after.0 != 0 && text.contains(r#""whole":false"#) && after.1.contains(&here(what)),
        Want::Same => at_once && after.0 == 0,
    };
    let has = case.has.is_none_or(|what| text.contains(what));
    let lacks = case.lacks.is_none_or(|what| !after.1.contains(what));
    if is_good && has && lacks {
        return End::Good;
    }
    End::Bad(format!(
        "asked at once {before:?}, after the change {after:?}, has {has}, lacks {lacks}, it printed {printed:?}"
    ))
}

/// What went wrong in some cases, each by its place in the list and in words, and what the kernel refused.
type Ends = (Vec<(usize, String)>, Vec<(usize, String)>);

/// Runs so many of these cases at once, by their places. Where a call is hidden it stops at the first that goes wrong.
fn run_all(all: &[Case], places: &[usize], way: &str, blind: Option<i64>, at_once: usize) -> Ends {
    let (bad, refused) = (Mutex::new(Vec::new()), Mutex::new(Vec::new()));
    common::side_by_side(at_once, places, |place| {
        if blind.is_some() && !bad.lock().unwrap().is_empty() {
            return;
        }
        let case = &all[*place];
        match run(case, way, blind) {
            End::Good => {}
            End::Refused(why) => refused.lock().unwrap().push((*place, format!("{}: {why}", case.name))),
            End::Bad(why) => bad.lock().unwrap().push((*place, format!("{}: {why}", case.name))),
        }
    });
    (bad.into_inner().unwrap(), refused.into_inner().unwrap())
}

/// The places of the cases that can run where the recorder watches like this.
fn places(all: &[Case], way: &str) -> Vec<usize> {
    let runs = |place: &usize| {
        let case = &all[*place];
        !(case.traces && way == "trace") && case.by.is_none_or(|by| by == way)
    };
    (0..all.len()).filter(runs).collect()
}

fn ways() -> Vec<&'static str> {
    // gVisor has no user notification.
    if observer::can_notify() { vec!["notify", "trace"] } else { vec!["trace"] }
}

#[test]
fn a_record_knows_each_input() {
    for way in ways() {
        let all = cases();
        let places = places(&all, way);
        let (bad, refused) = run_all(&all, &places, way, None, 8);
        let ran = places.len() - refused.len();
        let left_out = all.len() - places.len();
        println!("{way}: {ran} cases ran, {left_out} are not for this way, the kernel refused {refused:?}");
        let bad: Vec<String> = bad.into_iter().map(|(_, what)| what).collect();
        assert!(bad.is_empty(), "{way}: {} of {ran} cases:\n{}", bad.len(), bad.join("\n"));
    }
}

/// Every call that `src/world.rs` reads, taken from its own text, so that a new one can not be forgotten here.
fn watched() -> Vec<(String, i64)> {
    let source = include_str!("../src/world.rs");
    let start = source.find("        match call.nr as c_long {").expect("the calls that the recorder reads");
    let part = &source[start..];
    let part = &part[..part.find("            number => ").expect("the calls that it does not know")];
    let mut names: Vec<&str> =
        part.split(|c: char| !c.is_ascii_alphanumeric() && c != '_').filter(|word| word.starts_with("SYS_")).collect();
    names.sort_unstable();
    names.dedup();
    let numbers = NUMBERS.iter().copied().collect::<BTreeMap<_, _>>();
    let number = |name: &str| *numbers.get(name).unwrap_or_else(|| panic!("{name} has no number in NUMBERS"));
    names.into_iter().map(|name| (name.to_owned(), number(name))).collect()
}

/// Calls that no case can rest on, each with the reason.
const NOT_TRIED: &[(&str, &str)] = &[
    ("SYS_rt_sigaction", "it brings nothing in, and tests/signals.rs has what comes of it"),
    ("SYS_exit", "it brings nothing in, and src/killed.rs has what comes of it"),
    ("SYS_exit_group", "as exit"),
    ("SYS_faccessat", "the recorder's own test look, so every record is incomplete without it"),
    ("SYS_fork", "only units have use for it, and tests/marks.rs has them"),
    ("SYS_vfork", "as fork"),
    ("SYS_clone", "as fork"),
    ("SYS_clone3", "as fork"),
    (
        "SYS_io_submit",
        "only who reads from an output of its own shows it, and `what_comes_in_by_standard_error_is_a_gap` has that",
    ),
    ("SYS_prctl", "only units have use for it, and it says only who takes in an orphan"),
    ("SYS_setfsgid", "a namespace that anybody may make has one user and one group, so there is nobody else to become"),
    ("SYS_setfsuid", "as setfsgid"),
    ("SYS_setgid", "as setfsgid"),
    ("SYS_setgroups", "as setfsgid"),
    ("SYS_setregid", "as setfsgid"),
    ("SYS_setresgid", "as setfsgid"),
    ("SYS_setresuid", "as setfsgid"),
    ("SYS_setreuid", "as setfsgid"),
    ("SYS_setuid", "as setfsgid"),
];

/// The case that notices where one of these calls is hidden, which has another word for it. That only saves time: where this case does
/// not notice, all the others are tried.
const NOTICED_BY: &[(&str, &str)] = &[
    ("SYS_capset", "root without its rights, to read"),
    ("SYS_connect", "a TCP server outside"),
    ("SYS_execve", "a program put earlier on PATH"),
    ("SYS_fcntl", "a try for a lock, by fcntl"),
    ("SYS_fgetxattr", "an extended attribute of a descriptor"),
    ("SYS_flock", "a wait for a lock that a timer ends"),
    ("SYS_getcwd", "the working directory"),
    ("SYS_getdents64", "a directory entry added"),
    ("SYS_getxattr", "an extended attribute"),
    ("SYS_ioctl", "the network interfaces, by ioctl"),
    ("SYS_listen", "a server that no bind named"),
    ("SYS_process_vm_readv", "the memory of another process"),
    ("SYS_process_vm_writev", "a write into another process"),
    ("SYS_ptrace", "hold of another process"),
    ("SYS_sendto", "a UDP server outside"),
    ("SYS_setsockopt", "nobody on its own port, which it has for IPv6 alone"),
    ("SYS_socket", "the network interfaces, by a call that never stops"),
    ("SYS_sysinfo", "how much memory there is"),
    ("SYS_timer_settime", "a wait for a lock that a timer ends"),
    ("SYS_unshare", "root of a namespace below"),
];

/// Calls that no case can rest on under gVisor. It does not know the first two. A new attribute moves no time of the file
/// there, so what the record says of the file is the same whether the call was seen or not.
const NOT_ON_GVISOR: &[&str] = &[
    "SYS_openat2",
    "SYS_fchmodat2",
    "SYS_setxattr",
    "SYS_lsetxattr",
    "SYS_removexattr",
    "SYS_lremovexattr",
    "SYS_fsetxattr",
    "SYS_fremovexattr",
];

macro_rules! numbers {
    ($($name:ident)*) => { &[$((stringify!($name), libc::$name)),*] };
}

const NUMBERS: &[(&str, i64)] = numbers! {
    SYS_access SYS_alarm SYS_bind SYS_capget SYS_capset SYS_chdir SYS_chmod SYS_chown SYS_chroot SYS_clone SYS_clone3 SYS_connect
    SYS_creat SYS_execve SYS_execveat SYS_exit SYS_exit_group SYS_faccessat SYS_faccessat2 SYS_fanotify_mark
    SYS_fchmod SYS_fchmodat SYS_fchmodat2 SYS_fchown SYS_fchownat SYS_fcntl
    SYS_fgetxattr SYS_flistxattr SYS_flock SYS_fork SYS_fremovexattr SYS_fsetxattr SYS_fsmount SYS_futimesat SYS_getcwd SYS_getdents SYS_getdents64
    SYS_getpgid SYS_getpriority SYS_getsid SYS_getxattr SYS_inotify_add_watch SYS_io_submit SYS_ioctl SYS_ioprio_get SYS_kill
    SYS_lchown SYS_lgetxattr SYS_link SYS_linkat SYS_listen SYS_listxattr SYS_llistxattr SYS_lremovexattr SYS_lsetxattr
    SYS_lstat SYS_mkdir SYS_mkdirat SYS_mknod SYS_mknodat SYS_mount SYS_move_mount SYS_newfstatat SYS_open SYS_openat
    SYS_openat2 SYS_pidfd_open SYS_pidfd_send_signal SYS_pivot_root SYS_prctl SYS_prlimit64 SYS_process_vm_readv
    SYS_process_vm_writev SYS_ptrace SYS_readlink SYS_readlinkat SYS_removexattr SYS_rename SYS_renameat SYS_renameat2
    SYS_rmdir SYS_rt_sigaction SYS_rt_sigqueueinfo SYS_rt_tgsigqueueinfo SYS_sched_getaffinity SYS_sched_getattr
    SYS_sched_getparam SYS_sched_getscheduler SYS_sched_rr_get_interval SYS_sched_setattr SYS_sched_setparam
    SYS_sched_setscheduler SYS_seccomp SYS_sendmmsg SYS_sendmsg SYS_sendto SYS_setitimer SYS_setpriority SYS_setsockopt SYS_setxattr
    SYS_socket SYS_stat SYS_statfs SYS_statx SYS_symlink SYS_symlinkat SYS_sysinfo SYS_tgkill SYS_timer_settime
    SYS_tkill SYS_truncate SYS_umount2 SYS_uname SYS_unlink SYS_unlinkat SYS_utime SYS_utimensat SYS_utimes SYS_vfork
    SYS_fchdir SYS_unshare SYS_setfsgid SYS_setfsuid SYS_setgid SYS_setgroups SYS_sethostname SYS_setdomainname SYS_setregid SYS_setresgid SYS_setresuid
    SYS_setreuid SYS_setuid SYS_setns SYS_open_tree SYS_mount_setattr SYS_fspick
};

/// Without that, no case about a right shows anything, and the tests here would pass all the same.
#[test]
fn the_cases_about_rights_are_judged() {
    forms::rights_bind();
}

#[test]
fn hiding_any_call_from_the_recorder_makes_a_case_fail() {
    let unseen = Mutex::new(Vec::new());
    for way in ways() {
        let all = cases();
        let places = places(&all, way);
        // The first of these cases that goes wrong each time with this call hidden, and is good with nothing hidden. Else it is no evidence:
        // among so many at once one can go wrong by itself.
        let notices = |mut left: Vec<usize>, call: i64, at_once: usize| loop {
            let (bad, _) = run_all(&all, &left, way, Some(call), at_once);
            if bad.is_empty() {
                return None;
            }
            left.retain(|place| bad.iter().all(|(other, _)| other != place));
            // So it is asked again where it just went wrong with nothing hidden, as where others changed the network at each look.
            let is_proof = |(place, _): &(usize, String)| {
                let case = &all[*place];
                let goes_wrong = (0..5).find_map(|_| match run(case, way, None) {
                    End::Good => Some(matches!(run(case, way, Some(call)), End::Bad(_))),
                    End::Bad(why) | End::Refused(why) => {
                        println!("{way}: call {call}: {} is no evidence, with nothing hidden: {why}", case.name);
                        None
                    }
                });
                goes_wrong == Some(true)
            };
            if let Some((_, first)) = bad.into_iter().find(is_proof) {
                return Some(first);
            }
        };
        let try_without = |(name, call): &(String, i64)| {
            if let Some((_, why)) = NOT_TRIED.iter().find(|(other, _)| other == name) {
                return println!("{way}: {name} not tried: {why}");
            }
            // A case that names this call comes first and alone, since it is the likely one to notice.
            let short = name.trim_start_matches("SYS_").trim_end_matches("64");
            let is_named = |place: &usize| {
                let case = &all[*place];
                case.command.iter().any(|word| word == short) || NOTICED_BY.contains(&(name.as_str(), case.name))
            };
            let (named, others) = places.iter().partition(|place| is_named(place));
            match notices(named, *call, 1).or_else(|| notices(others, *call, 8)) {
                Some(first) => {
                    println!("{way}: blind to {name}: {}", first.split(": asked").next().unwrap_or(&first))
                }
                None if !observer::can_notify() && NOT_ON_GVISOR.contains(&name.as_str()) => {
                    println!("{way}: {name} changes nothing here that a record holds");
                }
                None => unseen.lock().unwrap().push(format!("{way}: {name}")),
            }
        };
        common::side_by_side(16, &watched(), try_without);
    }
    let unseen = unseen.into_inner().unwrap();
    assert!(unseen.is_empty(), "no case rests on these calls: {unseen:?}");
}

/// A program whose threads end while they ask loses those calls. The shell that waits for it and then looks has lost none.
#[test]
fn a_shell_around_a_program_that_loses_calls_gets_no_gap() {
    let around = |line: &str| {
        let line = line.replace("ODD", *ODD);
        sh("a shell around a program that ends while it asks", &line, Want::Same).setup(file("a", "old"))
    };
    let lines = ["ODD ends-asking; [ -e a ]", "[ -e a ]; ODD ends-asking; true"];
    let all: Vec<Case> = (0..100).flat_map(|_| lines.map(around)).collect();
    for way in ways() {
        let (bad, _) = run_all(&all, &places(&all, way), way, None, 8);
        println!("{way}: {} of {}: {:?}", bad.len(), all.len(), bad.first());
        assert!(bad.is_empty(), "{way}: {} of {}: {:?}", bad.len(), all.len(), bad.first());
    }
}

/// A process of the work waits in a `read` until the recorder is gone, and then writes into a file that is open already. Neither
/// call stops, so only its end keeps it from writing. The kernel sends that end before anybody hears that the recorder is gone.
#[test]
fn a_recorder_that_is_killed_in_the_middle_leaves_no_record_and_its_work_ends() {
    for way in ways() {
        let d =
            std::env::temp_dir().canonicalize().unwrap().join(format!("observer-killed-{way}-{}", std::process::id()));
        fs::create_dir_all(&d).unwrap();
        let go = ["go", "go-below"].map(|name| {
            assert!(Command::new("mkfifo").arg(d.join(name)).status().unwrap().success());
            fs::OpenOptions::new().read(true).write(true).open(d.join(name)).unwrap()
        });
        let below = "exec 4> below 0<> go-below; : > begun-below; read go; echo b >&4; true 2>&- > after; echo c >&4";
        let line = format!("({below}) & exec 3> went-on 0<> go; : > begun; read go; echo b >&3");
        let mut work = Command::new(*OBSERVE)
            .args(["run", "--by", way, "-o", "record.json", "--", "/bin/sh", "-c", &line])
            .current_dir(&d)
            .env_clear()
            .env("PATH", "/usr/bin:/bin")
            .spawn()
            .unwrap();
        while !d.join("begun").exists() || !d.join("begun-below").exists() {
            std::thread::sleep(Duration::from_millis(1));
        }
        work.kill().unwrap();
        work.wait().unwrap();
        go.iter().for_each(|mut go| go.write_all(b"go\n").unwrap());
        std::thread::sleep(Duration::from_millis(500));
        let says = |name: &str| fs::read_to_string(d.join(name)).unwrap();
        // By notification what runs below the process that the recorder started goes on, until its next call that stops.
        if *way == *"notify" {
            let start = Instant::now();
            while says("below") != "b\nc\n" {
                assert!(start.elapsed() < Duration::from_secs(20), "{way}: below it said {:?}", says("below"));
                std::thread::sleep(Duration::from_millis(5));
            }
        } else {
            assert_eq!(says("below"), "", "{way}: a process of the work went on with nobody watching");
        }
        assert!(!d.join("after").exists(), "{way}: a call that stops was made with nobody watching");
        assert_eq!(says("went-on"), "", "{way}: the work went on with nobody watching");
        assert!(!d.join("record.json").exists(), "{way}: it left a record");
        fs::remove_dir_all(&d).unwrap();
    }
}

/// Runs `odd` with these words below the recorder, and gives its record. `during` runs beside it.
fn record_of(way: &str, d: &Path, words: &[&str], error: Stdio, during: impl FnOnce()) -> serde_json::Value {
    let mut work = Command::new(*OBSERVE)
        .args(["run", "--by", way, "-o", "record.json", "--", *ODD])
        .args(words)
        .current_dir(d)
        .env_clear()
        .stdin(Stdio::null())
        .stdout(fs::File::create(d.join("out")).unwrap())
        .stderr(error)
        .spawn()
        .unwrap();
    during();
    assert!(work.wait().unwrap().success(), "{way}: {words:?}");
    serde_json::from_slice(&fs::read(d.join("record.json")).unwrap()).unwrap()
}

/// Waits until the unit has made this file.
fn waits_until(way: &str, ready: &Path) {
    let until = Instant::now() + Duration::from_secs(20);
    while !ready.exists() {
        assert!(Instant::now() < until, "{way}: the unit does not come so far");
        std::thread::sleep(Duration::from_millis(1));
    }
}

/// The gaps of a record, and whether it says that it is whole.
fn gaps_of(record: &serde_json::Value) -> (bool, Vec<String>) {
    let gaps = record["gaps"].as_array().unwrap().iter().map(|gap| gap.as_str().unwrap().to_owned()).collect();
    (record["whole"].as_bool().unwrap(), gaps)
}

/// The kernel takes a path from memory that the program itself may only write to.
#[test]
fn a_path_that_the_program_could_not_read_itself_is_in_the_record() {
    let mut wrong = Vec::new();
    for way in ways() {
        let scratch = common::Scratch::new("by-write-only");
        scratch.write("input", "A");
        let record = record_of(way, &scratch.at, &["by-write-only", "input"], Stdio::null(), || {});
        assert_eq!(fs::read_to_string(scratch.at.join("out")).unwrap(), "A\n", "{way}");
        let is_asked = record["asked"].as_array().unwrap().iter().any(|one| one["ask"]["file"] == "input");
        if !is_asked && gaps_of(&record).0 {
            wrong.push(format!("{way}: {record}"));
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// A stranger takes the socket of the unit away and puts one of his own there. What he answers is not the unit's own.
#[test]
fn who_took_the_place_of_the_units_own_server_is_a_stranger() {
    let mut wrong = Vec::new();
    for way in ways() {
        for is_taken in [false, true] {
            let scratch = common::Scratch::new("own-server");
            let at = scratch.at.join("sock");
            let mut stranger = None;
            let record = record_of(way, &scratch.at, &["unix-calls-itself", "sock"], Stdio::null(), || {
                waits_until(way, &scratch.at.join("ready"));
                if is_taken {
                    fs::remove_file(&at).unwrap();
                    let server = UnixListener::bind(&at).unwrap();
                    stranger = Some(std::thread::spawn(move || server.accept().unwrap().0.write_all(b"B").unwrap()));
                }
                fs::write(scratch.at.join("go-on"), "").unwrap();
            });
            let says = fs::read_to_string(scratch.at.join("out")).unwrap();
            assert_eq!(says, if is_taken { "B\n" } else { "A\n" }, "{way}");
            let (_, gaps) = gaps_of(&record);
            let is_named = gaps.iter().any(|gap| gap.starts_with("network: unix sock: "));
            if is_named != is_taken {
                wrong.push(format!("{way}, taken by a stranger: {is_taken}: {gaps:?}"));
            }
            stranger.into_iter().for_each(|one| one.join().unwrap());
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// Something that the work made or opened before it changed its world, used after the change: a socket of the network before, or a
/// handle or a path of the mounts and the root before. Or the name of the machine is another one after it. The recorder asks from
/// outside. So the call that changes the world is a gap, and each unit has one that is open then or begins later, and so has what is used
/// outside the units. A change of the machine itself is the same, also one that the kernel refuses: another unit can ask just before it
/// is taken back. Where the kernel here refuses a world of its own, the test says NOT CHECKED.
#[test]
fn what_was_made_before_a_change_of_world_is_no_answer_after_it() {
    const MOVED: &str = "it went into a network of its own, with the sockets that it had";
    const CHANGED: &str = "namespace: the work changed its network, its mounts, its root or the machine's name";
    const BEFORE: &str = "host: what it asks over netlink: it has a socket that was made before";
    const STRANGER: &str = "got stranger";
    const NUMBERS: &str = "process: it names a process by a number that means another one in its pid namespace";
    // How, whether it is root of a user namespace, the unit whose record counts, what that has to say (nothing: it is whole),
    // and what the work prints where it did it.
    type Change = (&'static str, bool, Option<&'static str>, Option<&'static str>, &'static str);
    #[rustfmt::skip]
    let all: &[Change] = &[
        ("stays", false, None, Some("what it answers is not in the record"), STRANGER),
        ("unshare", false, None, Some(MOVED), STRANGER),
        ("unshare-net", true, None, Some(MOVED), STRANGER),
        ("thread", true, None, Some(MOVED), STRANGER),
        ("clone", false, None, Some(MOVED), STRANGER),
        ("clone3", false, None, Some(MOVED), STRANGER),
        ("units", false, Some("two"), Some(CHANGED), STRANGER),
        ("units-setns", true, Some("two"), Some(CHANGED), STRANGER),
        ("units-mount", false, Some("two"), Some(CHANGED), "two"),
        ("units-root", false, Some("two"), Some(CHANGED), "two"),
        ("units-handle", false, Some("two"), Some(CHANGED), "two"),
        ("units-beside", false, Some("two"), Some(CHANGED), "two"),
        ("units-socket", false, Some("two"), Some(CHANGED), "connect: No such file"),
        ("units-name", false, Some("two"), Some(CHANGED), "the name is other"),
        ("units-name-setns", true, Some("two"), Some(CHANGED), "the name is other"),
        ("units-mounts", false, Some("two"), Some(CHANGED), "two"),
        ("outside-root", false, Some(""), Some(CHANGED), "two"),
        ("beside-sethostname", false, Some("two"), Some(CHANGED), "two"),
        ("beside-setdomainname", false, Some("two"), Some(CHANGED), "two"),
        ("beside-setting", false, Some("two"), Some(CHANGED), "two"),
        ("beside-setting-by-link", false, Some("two"), Some(CHANGED), "two"),
        ("beside-sent", false, Some("two"), Some("host: interfaces: it changed while the work ran"), "two: up true"),
        ("beside-ioctl", false, Some("two"), Some(CHANGED), "two"),
        ("beside-netlink", false, Some("two"), Some(CHANGED), "two"),
        // Who only asks changes nothing.
        ("beside-ioctl-asks", false, Some("two"), None, "two"),
        ("beside-netlink-asks", false, Some("two"), None, "two"),
        // The child sees the policy of the process in unit one, 3 (SCHED_BATCH), and not that of the work's first process, 0.
        ("units-pid", false, Some("two"), Some(NUMBERS), "is 3"),
        ("units-plain", false, Some("two"), None, "two"),
        ("units-netlink", false, Some("two"), Some(BEFORE), "two asks: 20"),
        ("units-netlink-forked", false, Some("two"), Some(BEFORE), "two asks: 20"),
        ("units-netlink-sent", false, Some("two"), Some(BEFORE), "two asks: 20"),
        ("units-netlink-closed", false, Some("two"), None, "two: up true"),
    ];
    let runs: Vec<_> = ways().into_iter().flat_map(|way| all.iter().map(move |one| (way, one))).collect();
    let (wrong, not_checked) = (Mutex::new(Vec::new()), Mutex::new(Vec::new()));
    common::side_by_side(8, &runs, |(way, (how, is_root, unit, wants, does))| {
        let name = format!("{how} by {way}");
        match world_of(how, *is_root, *unit, way) {
            Err(why) => not_checked.lock().unwrap().push(format!("{name}: {why}")),
            Ok((printed, _)) if !printed.contains(does) => {
                wrong.lock().unwrap().push(format!("{name}: the work did not do it: {printed:?}"));
            }
            Ok((_, (is_whole, gaps))) => {
                let is_right = match wants {
                    Some(what) => !is_whole && gaps.iter().any(|gap| gap.contains(what)),
                    None => is_whole,
                };
                if !is_right {
                    wrong.lock().unwrap().push(format!("{name}: whole {is_whole}, gaps {gaps:?}"));
                }
            }
        }
    });
    let not_checked = not_checked.into_inner().unwrap();
    not_checked.iter().for_each(|one| println!("NOT CHECKED: {one}"));
    println!("{} of {} runs checked", runs.len() - not_checked.len(), runs.len());
    let wrong = wrong.into_inner().unwrap();
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// Runs `odd world HOW` below the recorder, as root of a user namespace where that is asked, with a stranger who takes the port of
/// the work's server once it has closed. Gives what the work printed and the record of the unit, or why the kernel refused.
fn world_of(how: &str, is_root: bool, unit: Option<&str>, way: &str) -> Result<(String, (bool, Vec<String>)), String> {
    let scratch = common::Scratch::new(&format!("world-{how}-{way}"));
    let d = &scratch.at;
    for (dir, text) in [("d1", "one"), ("d2", "two")] {
        write(d.join(dir).join("x"), text);
    }
    fs::create_dir(d.join("marks")).unwrap();
    let port = common::free().port().to_string();
    let at = d.to_str().unwrap();
    let mut words: Vec<String> = vec![];
    if how == "beside-sent" {
        // All of it in a network of its own, in which it may do what root may do in this one.
        let root = forms::root().ok_or("no user namespace")?;
        let once = "\"$0\" world interface-once 0 && exec \"$@\"";
        words.extend(root.iter().chain(&["--net", "/bin/sh", "-c", once, *ODD]).map(|word| (*word).to_owned()));
    }
    if is_root {
        let root = forms::root().ok_or("no user namespace")?;
        // Beside the work, in the same user namespace, a stranger with a network and a name of its own. The work starts once it has one.
        let around = "unshare --net --uts sh -c 'echo $$ > holder; exec sleep 60' & n=0
            until [ -s holder ] || [ $n = 2000 ]; do sleep 0.01; n=$((n + 1)); done
            \"$@\"; ended=$?; kill $!; exit $ended";
        words.extend(root.iter().chain(&["/bin/sh", "-c", around, "sh"]).map(|word| (*word).to_owned()));
    }
    words.extend(
        [*OBSERVE, "run", "--by", way, "--root", at, "-o", "record.json", "--variable", "PATH"].map(str::to_owned),
    );
    if let Some(unit) = unit {
        words.extend(["--mark".to_owned(), format!("{at}/marks")]);
        // No name: what is used outside the units.
        words.extend((!unit.is_empty()).then(|| ["--unit".to_owned(), unit.to_owned()]).into_iter().flatten());
    }
    words.extend(["--", *ODD, "world", how, &port].map(str::to_owned));
    let mut work = Command::new(&words[0])
        .args(&words[1..])
        .current_dir(d)
        .env_clear()
        .env("PATH", "/usr/bin:/bin")
        .stdin(Stdio::null())
        .stdout(fs::File::create(d.join("out")).unwrap())
        .stderr(fs::File::create(d.join("error")).unwrap())
        .spawn()
        .unwrap();
    let (mut stranger, until) = (None, Instant::now() + Duration::from_secs(60));
    let ended = loop {
        if let Some(ended) = work.try_wait().unwrap() {
            break Some(ended);
        }
        if Instant::now() > until {
            let _ = work.kill();
            let _ = work.wait();
            break None;
        }
        // Once its own server has closed, the stranger takes the port and answers each caller.
        if stranger.is_none() && d.join("ready").exists() {
            stranger = std::net::TcpListener::bind(format!("127.0.0.1:{port}")).ok();
            stranger.iter().for_each(|server| server.set_nonblocking(true).unwrap());
        }
        if let Some(Ok((mut one, _))) = stranger.as_ref().map(std::net::TcpListener::accept) {
            let _ = one.write_all(b"stranger");
        }
        std::thread::sleep(Duration::from_millis(2));
    };
    let Some(ended) = ended else { return Ok(("it hung".to_owned(), (true, Vec::new()))) };
    let printed = fs::read_to_string(d.join("out")).unwrap_or_default();
    // Where it printed nothing, how it ended and what it said of errors tell why.
    let printed = if printed.is_empty() {
        format!("(nothing; {ended}; errors: {:?})", fs::read_to_string(d.join("error")).unwrap_or_default())
    } else {
        printed
    };
    if ended.code() == Some(3) {
        return Err(printed.trim().to_owned());
    }
    let Ok(record) = fs::read(d.join("record.json")) else {
        let error = fs::read_to_string(d.join("error")).unwrap_or_default();
        return Ok((format!("{printed} (no record, {ended}: {error})"), (true, Vec::new())));
    };
    Ok((printed, gaps_of(&serde_json::from_slice(&record).unwrap())))
}

/// Standard error can be a socket, a pipe or a file, and then something can come in there as well. What is in a file is a question. Who does
/// not read there has no gap for it.
#[test]
fn what_comes_in_by_standard_error_is_a_gap() {
    let mut wrong = Vec::new();
    for way in ways() {
        for (what, call) in [
            ("a socket", "read"),
            ("a socket", "sendfile"),
            ("a pipe", "tee"),
            ("a pipe", "splice"),
            ("a pipe", "vmsplice"),
            ("a socket", "io_submit"),
            ("a file", "io_submit"),
            ("a file", "read"),
            ("a file", "sendfile"),
            ("a socket", ""),
        ] {
            let scratch = common::Scratch::new("from-output");
            let input = scratch.write("input", "A");
            let (mut ours, theirs) = std::os::unix::net::UnixStream::pair().unwrap();
            let (end, mut other) = std::io::pipe().unwrap();
            ours.write_all(b"A").unwrap();
            other.write_all(b"A").unwrap();
            let error = match what {
                "a socket" => Stdio::from(std::os::fd::OwnedFd::from(theirs)),
                "a pipe" => Stdio::from(end),
                _ => Stdio::from(fs::OpenOptions::new().read(true).write(true).open(input).unwrap()),
            };
            let words = if call.is_empty() { vec!["by-write-only", "input"] } else { vec!["from-output", "2", call] };
            let record = record_of(way, &scratch.at, &words, error, || {});
            let (_, gaps) = gaps_of(&record);
            let is_named = gaps.iter().any(|gap| gap.starts_with("descriptor: descriptor 2 "));
            let is_asked = record["asked"].as_array().unwrap().iter().any(|one| one["ask"]["file"] == "input");
            let said = fs::read_to_string(scratch.at.join("said")).ok();
            let reads = !call.is_empty();
            if said.as_deref() != reads.then_some("A")
                || is_named != (reads && what != "a file")
                || is_asked != (what == "a file" || !reads)
            {
                wrong.push(format!("{way}, {what}, {call}: it read {said:?}, {gaps:?}"));
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// The kernel refuses to make what the unit asks for. What somebody else makes there afterwards is not the unit's own, and its
/// record has a question for it or is not whole. Where nobody comes, the record is whole.
#[test]
fn what_the_kernel_did_not_make_is_not_the_units_own() {
    let mut wrong = Vec::new();
    for way in ways() {
        for (how, name, reads) in [
            ("open", "n", "n"),
            ("open-new", "n", "n"),
            ("open-empty", "n", "n"),
            ("no-descriptor", "n", "n"),
            ("mkdir", "n", "n/x"),
            ("takes-away", "had", "had"),
        ] {
            for comes in [false, true] {
                let scratch = common::Scratch::new("is-refused");
                scratch.write("had", "A");
                let record = record_of(way, &scratch.at, &["is-refused", how, name, reads], Stdio::null(), || {
                    waits_until(way, &scratch.at.join("ready"));
                    if comes {
                        scratch.write(reads, "B");
                    }
                    fs::write(scratch.at.join("go-on"), "").unwrap();
                });
                let said = fs::read_to_string(scratch.at.join("out")).unwrap();
                assert_eq!(said, if comes { "B\n" } else { "nothing\n" }, "{way}, {how}");
                // Each of these waits for somebody by a file that this one makes.
                let (_, mut gaps) = gaps_of(&record);
                gaps.retain(|gap| !gap.starts_with("moved: go-on: "));
                let is_whole = gaps.is_empty();
                let here = |one: &&serde_json::Value| one["ask"]["file"] == reads;
                let asked: Vec<_> = record["asked"].as_array().unwrap().iter().filter(here).collect();
                // The digest of a file is in its answer. Of what was there or not at the first look nothing says what the unit read.
                let has_it = asked.iter().any(|one| !one["got"]["found"].is_null()) && how != "takes-away";
                if comes && is_whole && !has_it || !comes && !is_whole {
                    wrong.push(format!("{way}, {how}, somebody comes: {comes}: {gaps:?}, {asked:?}"));
                }
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// The same where several threads ask for it at once. The kernel refuses each of them, and the recorder hears of one only after it took the
/// call of another one. Where nobody comes, such a record can have a gap, since nobody can say then what the other one found.
#[test]
fn what_the_kernel_made_for_none_of_several_threads_is_not_the_units_own() {
    let mut wrong = Vec::new();
    for (way, comes) in ways().into_iter().flat_map(|way| [(way, false), (way, true)]) {
        let scratch = common::Scratch::new("are-refused");
        let names: Vec<_> = (0..40).map(|at| format!("n{at}")).collect();
        let record = record_of(way, &scratch.at, &["are-refused"], Stdio::null(), || {
            waits_until(way, &scratch.at.join("ready"));
            if comes {
                names.iter().for_each(|name| _ = scratch.write(name, "B"));
            }
            fs::write(scratch.at.join("go-on"), "").unwrap();
        });
        let said = fs::read_to_string(scratch.at.join("out")).unwrap();
        assert_eq!(said, format!("{}\n", if comes { "B" } else { "-" }.repeat(40)), "{way}");
        let (_, gaps) = gaps_of(&record);
        let has_gap = |name: &str| gaps.iter().any(|gap| gap.starts_with(&format!("moved: {name}: ")));
        let asked = record["asked"].as_array().unwrap();
        let is_asked =
            |name: &str| asked.iter().any(|one| one["ask"]["file"] == name && !one["got"]["found"].is_null());
        let with_gap = names.iter().filter(|name| has_gap(name)).count();
        println!("{way}, somebody comes: {comes}: {with_gap} of 40 with a gap");
        if comes {
            let held = names.iter().filter(|name| !has_gap(name) && !is_asked(name));
            wrong.extend(held.map(|name| format!("{way}: {name} is no question and no gap")));
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// The kernel does not move a directory to where a full one is, nor to another disk. What is there is as it was, and the unit's own is
/// where it was.
#[test]
fn what_is_where_a_directory_did_not_go_is_a_question() {
    let mut wrong = Vec::new();
    for way in ways() {
        for (to, error) in [("full", libc::ENOTEMPTY), ("/dev/shm", libc::EXDEV)] {
            let scratch = common::Scratch::new("does-not-move");
            let elsewhere = format!("{to}/{}", scratch.at.file_name().unwrap().display());
            let to = if to == "full" { to } else { &elsewhere };
            let there = scratch.at.join(to);
            fs::create_dir(&there).unwrap();
            fs::write(there.join("x"), "B").unwrap();
            let record = record_of(way, &scratch.at, &["does-not-move", to, "x"], Stdio::null(), || {});
            let said = fs::read_to_string(scratch.at.join("out")).unwrap();
            fs::remove_dir_all(&there).unwrap();
            assert_eq!(said, format!("Err(Some({error}))\nB\n"), "{way}, {to}");
            let (_, gaps) = gaps_of(&record);
            let asked = record["asked"].as_array().unwrap();
            let is_asked = asked.iter().any(|one| one["ask"]["file"] == format!("{to}/x"));
            // The name is no name of the unit's own in the list either.
            let is_listed =
                asked.iter().any(|one| one["ask"]["dir"][0] == *to && one["ask"]["dir"][1] == serde_json::json!([]));
            if !gaps.is_empty() || !is_asked || !is_listed {
                wrong.push(format!("{way}, {to}: {gaps:?}, {asked:?}"));
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// Before a call that changes a file or takes its place, the recorder takes a last look at it. If the kernel refuses the call, that was not the
/// last one: somebody else can still write there, and the unit reads that, by a descriptor that it has from before or as its first look at the
/// file. Nor is what he writes the unit's own then.
#[test]
fn what_a_unit_reads_after_a_refused_call_is_looked_at_where_the_kernel_changed_nothing() {
    let goes = |way: &'static str, reads: &str, comes: bool| {
        // What the record asks of the file where there was no such call.
        let (mut wrong, mut alone) = (Vec::new(), None);
        for how in ["nothing", "unlink", "away", "over", "directory", "write", "empty", "cut", "mode", "times"] {
            let scratch = common::Scratch::new(&format!("holds-{way}-{reads}-{comes}"));
            let file = scratch.write("full/x", "A");
            if reads == "locked" {
                fs::set_permissions(&file, fs::Permissions::from_mode(0o000)).unwrap();
            }
            let record = record_of(way, &scratch.at, &["holds", how, reads], Stdio::null(), || {
                waits_until(way, &scratch.at.join("ready"));
                if comes {
                    fs::set_permissions(&file, fs::Permissions::from_mode(0o644)).unwrap();
                    scratch.write("full/x", "B");
                }
                fs::write(scratch.at.join("go-on"), "").unwrap();
            });
            let said = fs::read_to_string(scratch.at.join("out")).unwrap();
            let first = if reads == "before" { "A" } else { "" };
            assert_eq!(said, format!("{first}{}", if comes { "BB" } else { "AA" }), "{way}, {how}, {reads}");
            let (_, mut gaps) = gaps_of(&record);
            gaps.retain(|gap| !gap.starts_with("moved: go-on: "));
            let asked = record["asked"].as_array().unwrap().iter().find(|one| one["ask"]["file"] == "full/x").cloned();
            let alone = alone.get_or_insert_with(|| asked.clone());
            let is_moved = gaps.iter().any(|gap| gap.starts_with("moved: full/x: "));
            let is_other = gaps.iter().any(|gap| !gap.starts_with("moved: full/x: "));
            // Who read it before has read two things where somebody wrote there. Else the question about what it read is as good as a gap.
            let is_told = is_moved || reads != "before" && asked.is_some() && asked == *alone;
            if is_other || if comes { !is_told } else { is_moved || asked.is_none() } {
                wrong.push(format!("{way}, {how}, reads {reads}, somebody writes: {comes}: {gaps:?}, {asked:?}"));
            }
        }
        wrong
    };
    // Each waits most of the time.
    let wrong: Vec<String> = std::thread::scope(|scope| {
        let all = ways().into_iter().flat_map(|way| {
            [("before", false), ("before", true), ("later", false), ("later", true), ("locked", true)]
                .map(|one| (way, one))
        });
        let all: Vec<_> = all.map(|(way, (reads, comes))| scope.spawn(move || goes(way, reads, comes))).collect();
        all.into_iter().flat_map(|one| one.join().unwrap()).collect()
    });
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// A program that listens to a file hears each open of it, also one that the recorder makes. So it makes none there, and the record says
/// what it does not know for that. Who hears of changes alone has a whole record.
#[test]
fn a_program_that_listens_hears_what_it_hears_when_nobody_watches() {
    let mut wrong = Vec::new();
    for (what, at) in [("all", "s/file"), ("all", "s"), ("all", "s/link"), ("changes", "s/file"), ("changes", "s")] {
        let scratch = common::Scratch::new("listens-to");
        scratch.write("s/file", "A");
        // The process of another test can have it open until its program starts, and the program here would hear the close.
        std::thread::sleep(Duration::from_millis(50));
        std::os::unix::fs::symlink("file", scratch.at.join("s/link")).unwrap();
        let words = ["listens-to", what, at, "s/file"];
        let alone = Command::new(*ODD).args(words).current_dir(&scratch.at).output().unwrap();
        let alone = String::from_utf8(alone.stdout).unwrap();
        assert!(alone.starts_with("2 names\n") && (what == "changes") == (alone == "2 names\n\n"), "it hears: {alone}");
        for way in ways() {
            let record = record_of(way, &scratch.at, &words, Stdio::null(), || {});
            let said = std::fs::read_to_string(scratch.at.join("out")).unwrap();
            let (_, gaps) = gaps_of(&record);
            let is_named =
                gaps.iter().any(|gap| gap.starts_with("look: ") && gap.contains("the work hears of each open"));
            if said != alone || is_named != (what == "all") || !is_named && !gaps.is_empty() {
                wrong.push(format!("{way}, {words:?}: {said:?} and not {alone:?}, with {gaps:?}"));
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// Who only asks whether a file is there, or what may be done with it, learns nothing of what it holds. So the recorder does not open it,
/// and a record of that holds when the file has another content.
#[test]
fn nobody_opens_a_file_where_a_program_only_asks_what_it_may_do_there() {
    let mut wrong = Vec::new();
    for way in ways() {
        for (call, right) in
            [("access", "0"), ("access", "4"), ("access", "6"), ("faccessat", "4"), ("faccessat2", "2")]
        {
            let scratch = common::Scratch::new("only-asks");
            let at = scratch.write("file", "A");
            let name = std::ffi::CString::new(at.to_str().unwrap()).unwrap();
            let news = unsafe { libc::inotify_init1(libc::IN_NONBLOCK | libc::IN_CLOEXEC) };
            // Not for a close: the process of another test has open what `write` read here, until its program starts, and closes it then. Whoever
            // opens the file from now on is heard by that.
            let all = libc::IN_ALL_EVENTS & !libc::IN_CLOSE;
            assert!(unsafe { libc::inotify_add_watch(news, name.as_ptr(), all) } >= 0);
            let record = record_of(way, &scratch.at, &["may", call, right, at.to_str().unwrap()], Stdio::null(), || {});
            // Each piece of news about a file has four numbers, and the second says what it is.
            let mut heard = [0u32; 1024];
            let size = unsafe { libc::read(news, heard.as_mut_ptr().cast(), size_of_val(&heard)) };
            let heard: Vec<_> = heard[..size.max(0) as usize / 4].chunks(4).map(|one| one[1]).collect();
            unsafe { libc::close(news) };
            let holds = || {
                let check =
                    Command::new(*OBSERVE).args(["check", "record.json"]).current_dir(&scratch.at).output().unwrap();
                check.status.success()
            };
            let before = holds();
            scratch.write("file", "B");
            let (edited, (is_whole, gaps)) = (holds(), gaps_of(&record));
            fs::remove_file(&at).unwrap();
            if !heard.is_empty() || !is_whole || [before, edited, holds()] != [true, true, false] {
                wrong.push(format!("{way}, {call} {right}: heard {heard:x?}, {before}, {edited}: {gaps:?}"));
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// A program that gets something else only because it is watched leaves no record that may be used. With each is the way of watching, if any,
/// by which it gets the same as alone.
#[test]
fn what_differs_only_where_it_is_watched_leaves_no_good_record() {
    use std::os::unix::process::CommandExt;
    let all = [
        // Each program in Rust ignores it by itself, and a shell leaves it as it is.
        ("kill -PIPE $$; echo it lives", ["notify", "trace"]),
        ("gives-itself", ["notify", ""]),
        ("own-filter", ["", ""]),
        ("own-filter-by-prctl", ["", ""]),
        ("own-filter-that-refuses", ["notify", "trace"]),
        ("own-strict-mode", ["", ""]),
        ("untraced-child", ["notify", ""]),
        ("own-listener", ["trace", ""]),
    ];
    let mut wrong = Vec::new();
    for ignores in [false, true] {
        // Without this, the test's own program says with what the work starts: that is in Rust, and ignores it.
        let as_said = |work: &mut Command| unsafe {
            work.pre_exec(move || {
                libc::signal(libc::SIGPIPE, if ignores { libc::SIG_IGN } else { libc::SIG_DFL });
                Ok(())
            });
        };
        for (what, same_by) in all {
            let scratch = common::Scratch::new("as-alone");
            scratch.write("input", "A");
            let run = |mut work: Command| {
                as_said(&mut work);
                let done = work.current_dir(&scratch.at).env_clear().stdin(Stdio::null()).output().unwrap();
                String::from_utf8(done.stdout).unwrap()
            };
            let words = if what.contains(' ') { vec!["/bin/sh", "-c", what] } else { vec![*ODD, what] };
            let mut alone = Command::new(words[0]);
            alone.args(&words[1..]);
            let alone = run(alone);
            for way in ways() {
                let mut watched = Command::new(*OBSERVE);
                watched.args(["run", "--by", way, "-o", "record.json", "--"]).args(&words);
                let said = run(watched);
                let record = serde_json::from_slice(&fs::read(scratch.at.join("record.json")).unwrap()).unwrap();
                let (is_whole, gaps) = gaps_of(&record);
                let is_same = said == alone;
                // Who gets the same has no gap for it, but where its own listener answers calls, the recorder does not see them.
                let is_named = gaps.iter().any(|gap| ["call: ", "process: "].iter().any(|kind| gap.starts_with(kind)));
                if (!is_same && is_whole)
                    || is_same != same_by.contains(&way)
                    || is_same && is_named && what != "own-listener"
                {
                    wrong.push(format!(
                        "{way}, {what}, SIGPIPE ignored: {ignores}: {said:?}, alone {alone:?}: {gaps:?}"
                    ));
                }
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}
