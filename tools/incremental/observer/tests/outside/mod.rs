//! What a program learns from other processes and from the machine, by calls that look as if they brought nothing in.

use super::{Case, both, case, changed, file, free_port, gap, has, hold, link, odd, once_ready, remove, serve, sh};
use crate::{Input, Want};
use std::fs;
use std::os::unix::net::UnixListener;

/// Another process has a lock on `l`.
fn held(d: &std::path::Path) {
    let lock = fs::File::create(d.join("l")).unwrap();
    lock.lock().unwrap();
    hold(lock);
}

/// The number of a process that has ended, and that nobody else has.
fn dead() -> String {
    let mut child = std::process::Command::new("/usr/bin/true").spawn().unwrap();
    child.wait().unwrap();
    child.id().to_string()
}

pub fn cases() -> Vec<Case> {
    let me = std::process::id().to_string();
    let name = format!("observer-{me}");
    let port = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let taken = port.local_addr().unwrap().to_string();
    hold(port);
    let shared = shared_listener(0);
    let (joined, replaced, shut, undone) = (free_port(), free_port(), free_port(), free_port());
    let join = |address: &str| {
        let port = address.rsplit(':').next().unwrap().parse().unwrap();
        once_ready(move |d| {
            shared_listener(port);
            fs::write(d.join("joined"), "").unwrap();
        })
    };
    let mut all = vec![
        // Locks.
        sh("a wait for a lock that a timer ends", "flock -w 0.2 l true || echo late", gap("lock: l")).setup(held),
        odd("who has a lock", &["getlk", "{d}/l"], gap("lock: l")).setup(file("l", "")),
        odd("whether anybody has a file open", &["lease", "{d}/l"], gap("lock: l")).setup(file("l", "")),
        // Servers.
        odd(
            "a path that a stranger serves already, then a call",
            &["unix-or-call", "{d}/sock"],
            gap("network: unix sock"),
        )
        .setup(|d| serve(d.join("sock"))),
        odd("the same without a file", &["abstract-or-call", &name], gap("network: unix @")).setup({
            let name = name.clone();
            move |_| {
                use std::os::linux::net::SocketAddrExt;
                let at = std::os::unix::net::SocketAddr::from_abstract_name(&name).unwrap();
                // The second way to watch finds it there already.
                if let Ok(server) = UnixListener::bind_addr(&at) {
                    std::thread::spawn(move || while server.accept().is_ok() {});
                }
            }
        }),
        sh(
            "a call to a server whose socket it only gave a mode",
            &format!("chmod 700 sock; {} unix sock", super::ODD),
            gap("network: unix sock"),
        )
        .setup(|d| serve(d.join("sock"))),
        sh(
            "a call through a link of its own",
            &format!("ln -s sock mine; {} unix mine", super::ODD),
            gap("network: unix mine"),
        )
        .setup(|d| serve(d.join("sock"))),
        odd("a call by an open directory", &["unix-by-fd", "{d}", "sock"], gap("network: unix sock"))
            .setup(|d| serve(d.join("sock"))),
        odd("a port that somebody else has", &["bind", &taken], gap("network: ")),
        odd("a port that a stranger shares with it", &["tcp-shared", &shared], gap(&format!("network: {shared}"))),
        odd(
            "a port that a stranger joins after the first call",
            &["tcp-joined", &joined],
            gap(&format!("network: {joined}")),
        )
        .during(join(&joined)),
        odd(
            "a port that a stranger takes after the own server",
            &["tcp-replaced", &replaced, "close"],
            gap(&format!("network: {replaced}")),
        )
        .during(join(&replaced)),
        odd("a call to port 0, where nobody can be", &["tcp", "127.0.0.1:0"], Want::Same),
        // Other processes.
        odd(
            "a process with a number that it chose",
            &["chooses"],
            gap("process: it made a process or a thread with a number"),
        ),
        odd("the group of another process", &["probe", "getpgid", &me], gap("process: it asks for a process")),
        odd("the session of another process", &["probe", "getsid", &me], gap("process: it asks for a process")),
        odd("the priority of another process", &["probe", "getpriority", &me], gap("process: it asks for a process")),
        odd("the limits of another process", &["probe", "prlimit", &me], gap("process: it asks for a process")),
        odd(
            "the scheduling of another process",
            &["probe", "sched_getparam", &me],
            gap("process: it asks for a process"),
        ),
        odd(
            "the processors of another process",
            &["probe", "sched_getaffinity", &me],
            gap("process: it asks for a process"),
        ),
        odd("the rights of another process", &["probe", "capget", &me], gap("process: it asks for a process")),
        odd("whether another thread lives", &["probe", "tkill", &me], gap("process: it asks for a process")),
        odd("whether another group lives", &["probe", "killpg", &me], gap("process: it asks for a process")),
        odd("the same of itself and of its child", &["probe-own"], Want::Same),
        sh("a process that has ended", &format!("test -d /proc/{} || echo gone", dead()), Want::Same),
        sh("what the client was given", "cat /proc/$PPID/environ | wc -c", gap("process: it reads environ")),
        // `/proc` by another way.
        sh(
            "a file by a link to its own directory",
            "cd s; cat ../l/a",
            gap("it leads through /proc/self by another way"),
        )
        .setup(both(file("s/a", "old"), link("l", "/proc/self/cwd"))),
        sh(
            "the same after the directory was looked at as a simple one",
            "mkdir t; echo x > t/a; cat t/a; rm -r t; ln -s /proc/self/cwd/s t; cat t/a",
            gap("it leads through /proc/self by another way"),
        )
        .setup(file("s/a", "old")),
        sh("a file of the kernel through a link", "cat up", gap("moved: up")).setup(link("up", "/proc/uptime")),
        // What a path says by its form.
        sh("a link with a slash after it", "stat -c %F l/", changed("file l"))
            .setup(both(file("s/a", "old"), link("l", "s")))
            .change(|d| {
                fs::remove_dir_all(d.join("s")).unwrap();
                fs::write(d.join("s"), "").unwrap();
            }),
        // A signal that ends a call.
        odd("a signal that ended a call", &["ended", "0", ""], gap("signal: one ended a call")).only_by("notify"),
        odd("a signal that ended the last call", &["ended", "0", "exit_group"], gap("signal: one ended a call"))
            .only_by("notify"),
        odd("the same of a thread", &["ended", "0", "exit"], gap("signal: one ended a call")).only_by("notify"),
        odd("a signal after which the call was made again", &["ended", "restart", ""], Want::Same).only_by("notify"),
        odd("a signal while a tracer watches", &["ended", "0", ""], Want::Same).only_by("trace"),
        // What a program is born with.
        sh("a pipe that nobody reads any more", "yes 2> said | head -n 1 > first; cat said", Want::Same)
            .change(both(remove("said"), remove("first")))
            .leaves(),
        case("walking a tree", &["/usr/bin/find", "{d}/s"], changed("names in s"))
            .setup(file("s/a", "old"))
            .change(file("s/b", "")),
    ];
    let probes = [
        "ioprio_get",
        "sched_getattr",
        "sched_getscheduler",
        "sched_rr_get_interval",
        "tgkill",
        "rt_sigqueueinfo",
        "rt_tgsigqueueinfo",
    ];
    for call in probes {
        all.push(odd("another process by one more call", &["probe", call, &me], gap("process: it asks for a process")));
    }
    if lets_go_of_a_port() {
        for (address, way) in [(shut, "shutdown"), (undone, "unspec")] {
            let name = "a port that a stranger takes after the own server, which stays open and takes nothing more";
            let of = odd(name, &["tcp-replaced", &address, way], gap(&format!("network: {address}")));
            all.push(of.during(join(&address)));
        }
    } else {
        println!("not tried, since the kernel refuses it: a stranger takes the port of a server that is still open");
    }
    if observer::can_notify() {
        // Some releases of gVisor wait for a writer there themselves, also when nobody watches.
        let line = "mkfifo p 2>/dev/null; chmod 755 p; ./p 2>/dev/null; rm p";
        all.push(sh("a FIFO that is run as a program", line, Want::Same));
    }
    all.push(has(sh("what the kernel can mount", "cat /proc/filesystems", Want::Same), r#"{"host":"filesystems"}"#));
    for call in ["alarm", "setitimer"] {
        let wait = odd("a wait for a lock with a timer", &["timed-lock", call, "{d}/l"], gap("lock: l"));
        all.push(wait.setup(file("l", "")));
    }
    let mut unnamed = sh("output to a file that no name leads to", "echo out; echo err >&2", Want::Same);
    unnamed.input = Input::Unnamed;
    all.push(unnamed);
    for fact in ["hostname", "identity", "terminal"] {
        let what: &'static str = match fact {
            "hostname" => r#"{"host":"hostname"}"#,
            "identity" => "capabilities ",
            _ => r#"{"host":"terminal"}"#,
        };
        all.push(has(odd("a fact of the machine or of the process, whole", &["uname"], Want::Same), what));
    }
    // What the process was born with, where the work asks for it or tries to change it.
    let limit = r#"{"host":"limit nproc"}"#;
    for call in ["getrlimit", "prlimit64", "setrlimit"] {
        all.push(has(odd("a limit by one call", &["born-with", call], Want::Same), limit));
    }
    all.push(has(sh("all limits as a text", "cat /proc/self/limits", Want::Same), r#"{"host":"limit locks"}"#));
    all.push(has(
        sh("one limit in the state of a process", "wc -l /proc/self/status", Want::Same),
        r#"{"host":"limit sigpending"}"#,
    ));
    let calls = [
        "getpriority",
        "setpriority",
        "ioprio_get",
        "ioprio_set",
        "sched_getscheduler",
        "sched_getparam",
        "sched_getattr",
        "sched_rr_get_interval",
        "sched_setscheduler",
        "sched_setparam",
        "sched_setattr",
    ];
    for call in calls {
        let of = odd("the priority by one call", &["born-with", call], Want::Same);
        all.push(has(of, r#"{"host":"priority"}"#));
    }
    all.push(has(sh("the priority as a text", "wc -l /proc/self/stat", Want::Same), r#"{"host":"priority"}"#));
    all
}

/// Whether somebody else can have the port of a server that is still open and only stopped listening. With gVisor's own network
/// nobody can.
fn lets_go_of_a_port() -> bool {
    use std::os::fd::AsRawFd;
    let server = std::net::TcpListener::bind(free_port()).unwrap();
    unsafe { libc::shutdown(server.as_raw_fd(), libc::SHUT_RDWR) };
    try_listener(server.local_addr().unwrap().port()).is_ok()
}

/// A server that shares its port with whoever else asks for that.
fn shared_listener(port: u16) -> String {
    try_listener(port).unwrap_or_else(|why| panic!("port {port}: {why}"))
}

fn try_listener(port: u16) -> std::io::Result<String> {
    use std::os::fd::{FromRawFd, OwnedFd};
    unsafe {
        let socket = libc::socket(libc::AF_INET, libc::SOCK_STREAM | libc::SOCK_CLOEXEC, 0);
        let one = 1;
        libc::setsockopt(socket, libc::SOL_SOCKET, libc::SO_REUSEPORT, (&raw const one).cast(), 4);
        // A server that only stopped listening still has its port.
        libc::setsockopt(socket, libc::SOL_SOCKET, libc::SO_REUSEADDR, (&raw const one).cast(), 4);
        let mut at: libc::sockaddr_in = std::mem::zeroed();
        at.sin_family = libc::AF_INET as _;
        at.sin_port = port.to_be();
        at.sin_addr.s_addr = u32::from(std::net::Ipv4Addr::LOCALHOST).to_be();
        let size = size_of::<libc::sockaddr_in>() as libc::socklen_t;
        let owned = OwnedFd::from_raw_fd(socket);
        if libc::bind(socket, (&raw const at).cast(), size) != 0 || libc::listen(socket, 8) != 0 {
            return Err(std::io::Error::last_os_error());
        }
        let mut len = size;
        libc::getsockname(socket, (&raw mut at).cast(), &raw mut len);
        hold(owned);
        Ok(format!("127.0.0.1:{}", u16::from_be(at.sin_port)))
    }
}
