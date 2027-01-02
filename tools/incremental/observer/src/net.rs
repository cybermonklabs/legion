//! Who would answer a connection on this machine, from the kernel's own table of sockets.
//!
//! The listeners of TCP come over netlink (sock_diag) where the process has the recorder's own network: the kernel walks its table
//! of listeners alone for that. Its tables in `/proc` give the listeners first too, but to find the row after the last one the
//! kernel walks its whole table of connections, which has hundreds of thousands of places on a large machine, and it does so at
//! each look. A kernel without the module for sock_diag can answer as if nobody were there (the Kata kernel lacks it), so the
//! recorder asks first for a listener of its own, and believes sock_diag only where that one is in the answer.

use crate::answer::open;
use crate::mem;
use libc::{
    AF_INET, AF_INET6, AF_NETLINK, EADDRNOTAVAIL, EAGAIN, EIO, ENOENT, EPERM, IP_BIND_ADDRESS_NO_PORT, IPPROTO_IP,
    IPPROTO_IPV6, IPPROTO_TCP, IPPROTO_UDP, IPV6_V6ONLY, NETLINK_SOCK_DIAG, SOCK_CLOEXEC, SOCK_DGRAM, SOCK_STREAM,
    bind, c_int, in_addr, in6_addr, setsockopt, sockaddr_in, sockaddr_in6, socket,
};
use std::collections::HashSet;
use std::fs::File;
use std::hash::Hash;
use std::io::Read;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::path::{Path, PathBuf};
use std::sync::OnceLock;

/// Where to ask who has a socket in the network of a process.
pub struct Tables {
    /// The kernel's tables of that network: `/proc/<number>/net`, or a planted directory.
    pub at: PathBuf,
    /// Whether sock_diag may be asked: that network is the recorder's own, and no tables are planted.
    pub is_ours: bool,
    /// What sock_diag does: the kernel's answer, or a planted fault.
    pub diag: Diag,
}

/// What sock_diag does: the kernel's answer, or a planted fault of a kernel or a sandbox.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Diag {
    /// The kernel's answer.
    #[default]
    Kernel,
    /// It says that nobody listens, to each question.
    Deaf,
    /// It refuses the socket, as a sandbox can.
    Refused,
    /// The kernel answers as one without the module for TCP.
    Missing,
}

/// Whether the machine has nothing to do with it that a socket can have this address: each one that has a network has it,
/// or it is no address of one machine.
pub fn is_everywhere(ip: IpAddr) -> bool {
    ip.is_unspecified() || ip.is_multicast() || matches!(ip, IpAddr::V4(ip) if ip.is_loopback() || ip.is_broadcast())
}

/// Whether the kernel lets a socket have this address now. It says so without a port, so nobody is kept from one meanwhile.
pub fn has_address(at: SocketAddr) -> Result<bool, i32> {
    let last = || std::io::Error::last_os_error().raw_os_error().unwrap_or(EIO);
    let one = unsafe { socket(if at.is_ipv4() { AF_INET } else { AF_INET6 }, SOCK_DGRAM | SOCK_CLOEXEC, 0) };
    if one < 0 {
        return Err(last());
    }
    let one = unsafe { OwnedFd::from_raw_fd(one) };
    let on: c_int = 1;
    unsafe { setsockopt(one.as_raw_fd(), IPPROTO_IP, IP_BIND_ADDRESS_NO_PORT, (&raw const on).cast(), 4) };
    let gave = match at {
        SocketAddr::V4(at) => {
            let mut to: sockaddr_in = unsafe { std::mem::zeroed() };
            to.sin_family = AF_INET as _;
            to.sin_addr = in_addr { s_addr: u32::from_ne_bytes(at.ip().octets()) };
            unsafe { bind(one.as_raw_fd(), (&raw const to).cast(), size_of_val(&to) as _) }
        }
        SocketAddr::V6(at) => {
            let mut to: sockaddr_in6 = unsafe { std::mem::zeroed() };
            to.sin6_family = AF_INET6 as _;
            to.sin6_addr = in6_addr { s6_addr: at.ip().octets() };
            to.sin6_scope_id = at.scope_id();
            unsafe { bind(one.as_raw_fd(), (&raw const to).cast(), size_of_val(&to) as _) }
        }
    };
    match if gave == 0 { 0 } else { last() } {
        0 => Ok(true),
        EADDRNOTAVAIL => Ok(false),
        error => Err(error),
    }
}

/// Whether what goes to this address stays on this machine.
pub fn is_here(at: SocketAddr) -> bool {
    let ip = at.ip();
    if ip.is_loopback() || ip.is_unspecified() {
        return true;
    }
    // Whoever joined a group answers, on any machine.
    if is_everywhere(ip) {
        return false;
    }
    // A machine can be set so that a socket may have any address there is.
    let any = format!("/proc/sys/net/ipv{}/ip_nonlocal_bind", if ip.is_ipv4() { 4 } else { 6 });
    has_address(at) == Ok(true) && mem::text_of(any).map_or_else(|error| error == ENOENT, |set| set.trim() == "0")
}

/// Where a connection to this address goes: one to the empty address goes to this machine.
pub fn end(ip: IpAddr) -> IpAddr {
    match ip {
        IpAddr::V4(ip) if ip.is_unspecified() => Ipv4Addr::LOCALHOST.into(),
        IpAddr::V6(ip) if ip.is_unspecified() => Ipv6Addr::LOCALHOST.into(),
        ip => ip,
    }
}

/// Whether a socket with the first address also has the second: `[::]` is every address, those of IPv4 too, and `0.0.0.0`
/// is each one of IPv4.
pub fn covers(one: IpAddr, other: IpAddr) -> bool {
    one == other || one.is_unspecified() && (one.is_ipv6() || other.is_ipv4())
}

/// Whether this is Linux itself. gVisor can not hold a call for somebody else.
static LISTENERS_FIRST: std::sync::LazyLock<bool> = std::sync::LazyLock::new(crate::notify::works);

/// Why there is no answer to the question who listens at an address.
pub fn why(error: i32) -> String {
    match error {
        EAGAIN => "the list of who listens changed at each look, so somebody can be missing in it".to_owned(),
        error => format!("error {error} at the question who listens there"),
    }
}

/// The kernel's numbers of the sockets that a connection to this address can reach: the one that
/// has the very address, else each one that takes any address. Empty where nobody listens.
/// `tables` is where the process that connects has the tables: its network may be one of its own.
pub fn listeners(tables: &Tables, protocol: i32, to: SocketAddr) -> Result<Vec<u64>, i32> {
    let ip = end(to.ip());
    // An IPv6 socket for any address also takes IPv4 connections.
    let mut there = on_port(tables, protocol, to.port(), ip.is_ipv4())?;
    there.retain(|one| one.takes_calls);
    // Several can share an address, and the kernel picks one of them for each call.
    let at = |is_it: &dyn Fn(IpAddr) -> bool| -> Vec<u64> {
        there.iter().filter(|one| is_it(one.address.ip())).map(|one| one.inode).collect()
    };
    let exact = at(&|other| other == ip);
    Ok(if exact.is_empty() { at(&|other| other.is_unspecified()) } else { exact })
}

/// The kernel's numbers of the sockets that keep this address from another one. Of TCP the kernel shows only those that
/// listen.
pub fn holders(tables: &Tables, protocol: i32, at: SocketAddr) -> Result<Vec<u64>, i32> {
    let mut there = on_port(tables, protocol, at.port(), true)?;
    let is_covered = |one: &Socket<SocketAddr>| covers(one.address.ip(), at.ip());
    there.retain(|one| is_covered(one) || covers(at.ip(), one.address.ip()));
    // Beside one that has a part of the address only, somebody else can have another part, and of TCP he need not be listed.
    if protocol == IPPROTO_TCP && !there.iter().any(is_covered) {
        there.clear();
    }
    Ok(there.iter().map(|one| one.inode).collect())
}

/// Whether the kernel surely has a port left where it is to pick one: this network has not half as many sockets as ports that
/// it picks from, so one is left also where many come before the call. All sockets count, whatever port they have, and the
/// closed connections that keep one for a while. A kernel that has no such counts passes for one with a port left. `tables`
/// as for [`listeners`].
pub fn has_ports(tables: &Path) -> Result<bool, i32> {
    let read = |path: &Path| match mem::text_of(path) {
        Err(ENOENT) => Ok(None),
        text => text.map(Some),
    };
    let Some(text) = read(&tables.join("sockstat"))? else { return Ok(true) };
    let count = |row: &str, name: &str| {
        let mut words = text.lines().find_map(|line| line.strip_prefix(row))?.split_ascii_whitespace();
        words.find(|word| *word == name)?;
        words.next()?.parse::<u32>().ok()
    };
    let there = count("sockets:", "used").zip(count("TCP:", "tw")).map(|(used, closed)| used + closed).ok_or(EIO)?;
    let range = read(Path::new("/proc/sys/net/ipv4/ip_local_port_range"))?.unwrap_or_default();
    let range: Vec<u32> = range.split_ascii_whitespace().filter_map(|port| port.parse().ok()).collect();
    Ok(range.len() != 2 || there < (range[1] + 1).saturating_sub(range[0]) / 2)
}

/// The sockets with this port. Those of IPv4 are left out where nobody asks for them.
fn on_port(tables: &Tables, protocol: i32, port: u16, with_four: bool) -> Result<Vec<Socket<SocketAddr>>, i32> {
    if protocol == IPPROTO_TCP && tables.is_ours && answers(tables.diag) {
        // Where its answer can lack somebody, the tables say it.
        if let Ok(all) = by_diag(port, with_four, tables.diag) {
            return Ok(all);
        }
    }
    let (four, six, waits) = match protocol {
        IPPROTO_TCP => ("tcp", "tcp6", 0x0a),
        IPPROTO_UDP => ("udp", "udp6", 0x07),
        _ => return Err(EIO),
    };
    let is_tcp = protocol == IPPROTO_TCP;
    let read = |row: &[u8]| {
        let row = String::from_utf8_lossy(row);
        let c: Vec<&str> = row.split_ascii_whitespace().collect();
        let state = c.get(3).and_then(|state| u8::from_str_radix(state, 16).ok());
        let inode = c.get(9).and_then(|inode| inode.parse().ok());
        let (Some(address), Some(state), Some(inode)) = (c.get(1).and_then(|a| address(a)), state, inode) else {
            return Err(EIO); // a table of another shape says nothing
        };
        Ok(match state == waits {
            // Linux gives the listeners first, and the open connections can be many. gVisor has no order.
            false if is_tcp && *LISTENERS_FIRST => Row::End,
            false if is_tcp => Row::Other,
            takes_calls => Row::Socket(Socket { inode, address, takes_calls }),
        })
    };
    // The rows of open connections cost a walk through all of the kernel's table, so one row at a time.
    let piece = if is_tcp && *LISTENERS_FIRST { 150 } else { ALL };
    let mut all = Vec::new();
    for table in [four, six].into_iter().skip(usize::from(!with_four)) {
        match sockets(|| Rows::open(&tables.at.join(table), piece), read) {
            Err(ENOENT) if table == six => {} // no IPv6 here
            there => all.extend(there?.into_iter().filter(|one| one.address.port() == port)),
        }
    }
    Ok(all)
}

/// Whether sock_diag shows the listeners of TCP in the recorder's own network: a listener of the recorder's own, of each family, is
/// in its answer. It is asked once, as the recorder starts and before any work runs ([`prepare`]), so that the port which the
/// recorder holds for it is kept from nobody.
fn answers(diag: Diag) -> bool {
    static ASKED: [OnceLock<bool>; 4] = [const { OnceLock::new() }; 4];
    *ASKED[diag as usize].get_or_init(|| shows_own(diag))
}

/// Asks whether sock_diag shows the listeners ([`answers`]). Before the work runs.
pub fn prepare(diag: Diag) {
    answers(diag);
}

fn shows_own(diag: Diag) -> bool {
    [AF_INET, AF_INET6].into_iter().all(|family| {
        own_listener(family).is_some_and(|(_held, port, inode)| {
            dump(family, port, diag).is_ok_and(|all| all.iter().any(|one| one.inode == inode))
        })
    })
}

/// A listener of TCP of this family at each address and a port that the kernel picks: the socket, its port and its number.
fn own_listener(family: i32) -> Option<(OwnedFd, u16, u64)> {
    let one = unsafe { socket(family, SOCK_STREAM | SOCK_CLOEXEC, 0) };
    if one < 0 {
        return None;
    }
    let one = unsafe { OwnedFd::from_raw_fd(one) };
    if family == AF_INET6 {
        // It keeps no port of IPv4 from anybody.
        let on: c_int = 1;
        unsafe { setsockopt(one.as_raw_fd(), IPPROTO_IPV6, IPV6_V6ONLY, (&raw const on).cast(), 4) };
    }
    let mut at: sockaddr_in6 = unsafe { std::mem::zeroed() };
    at.sin6_family = family as _;
    let size = if family == AF_INET { size_of::<sockaddr_in>() } else { size_of::<sockaddr_in6>() };
    let mut length = size as libc::socklen_t;
    let mut stat: libc::stat = unsafe { std::mem::zeroed() };
    let is_made = unsafe {
        bind(one.as_raw_fd(), (&raw const at).cast(), length) == 0
            && libc::listen(one.as_raw_fd(), 1) == 0
            && libc::getsockname(one.as_raw_fd(), (&raw mut at).cast(), &raw mut length) == 0
            && libc::fstat(one.as_raw_fd(), &raw mut stat) == 0
    };
    // The port is at the same place in both forms of an address.
    is_made.then(|| (one, u16::from_be(at.sin6_port), stat.st_ino))
}

/// The listeners of TCP at this port in the recorder's own network, by sock_diag: those of IPv6, and of IPv4 where asked.
fn by_diag(port: u16, with_four: bool, diag: Diag) -> Result<Vec<Socket<SocketAddr>>, i32> {
    let mut all = Vec::new();
    for family in [AF_INET, AF_INET6].into_iter().skip(usize::from(!with_four)) {
        all.extend(dump(family, port, diag)?);
    }
    Ok(all)
}

/// The kernel gives a dump in parts of at least a page (`NLMSG_GOODSIZE`), and it stops its walk only where the next message does
/// not fit. So a first part that has no more bytes than this came from one whole walk.
const WHOLE: usize = 2048;

/// The state of a socket that listens.
const TCP_LISTEN: u8 = 10;

/// The listeners of TCP of one family at this port, as sock_diag gives them. `EAGAIN` where the answer came in more than one part:
/// the kernel finds its place again by a count then, and can pass over one that stays, as in the tables.
fn dump(family: i32, port: u16, diag: Diag) -> Result<Vec<Socket<SocketAddr>>, i32> {
    let protocol = match diag {
        Diag::Kernel => IPPROTO_TCP,
        Diag::Deaf => return Ok(Vec::new()),
        Diag::Refused => return Err(EPERM),
        // No kernel has a module for the protocol of experiments, so it answers as one without the module for TCP.
        Diag::Missing => 253,
    };
    let last = || std::io::Error::last_os_error().raw_os_error().unwrap_or(EIO);
    let asks = unsafe { socket(AF_NETLINK, SOCK_DGRAM | SOCK_CLOEXEC, NETLINK_SOCK_DIAG) };
    if asks < 0 {
        return Err(last());
    }
    let asks = unsafe { OwnedFd::from_raw_fd(asks) };
    // `struct nlmsghdr`, then `struct inet_diag_req_v2`: the sockets of TCP of this family that listen, at this port.
    let mut ask = [0u8; 72];
    ask[0..4].copy_from_slice(&72_u32.to_ne_bytes());
    ask[4..6].copy_from_slice(&20_u16.to_ne_bytes()); // SOCK_DIAG_BY_FAMILY
    ask[6..8].copy_from_slice(&((libc::NLM_F_REQUEST | libc::NLM_F_DUMP) as u16).to_ne_bytes());
    ask[16] = family as u8;
    ask[17] = protocol as u8;
    ask[20..24].copy_from_slice(&(1_u32 << TCP_LISTEN).to_ne_bytes());
    // No extensions (`idiag_ext` 0): a message then has no more than about 140 bytes, and the rule of WHOLE rests on that.
    ask[24..26].copy_from_slice(&port.to_be_bytes());
    ask[64..72].fill(0xff); // INET_DIAG_NOCOOKIE
    if unsafe { libc::send(asks.as_raw_fd(), ask.as_ptr().cast(), ask.len(), 0) } != ask.len() as isize {
        return Err(last());
    }
    let (mut all, mut text, mut is_whole) = (Vec::new(), vec![0u8; 1 << 15], true);
    for part in 0.. {
        let got = unsafe { libc::recv(asks.as_raw_fd(), text.as_mut_ptr().cast(), text.len(), 0) };
        let got = usize::try_from(got).map_err(|_| last())?;
        is_whole &= part > 0 || got <= WHOLE;
        let mut at = 0;
        while at + 16 <= got {
            let length = u32::from_ne_bytes(text[at..at + 4].try_into().unwrap_or_default()) as usize;
            let kind = c_int::from(u16::from_ne_bytes([text[at + 4], text[at + 5]]));
            let Some(message) = text.get(at + 16..at + length) else { return Err(EIO) };
            let error =
                || message.get(..4).map_or(EIO, |error| -i32::from_ne_bytes(error.try_into().unwrap_or_default()));
            match kind {
                // A dump ends so also where it failed, with the error in it.
                libc::NLMSG_DONE => {
                    return match error() {
                        0 if is_whole => Ok(all),
                        0 => Err(EAGAIN),
                        error => Err(error),
                    };
                }
                libc::NLMSG_ERROR => return Err(if error() == 0 { EIO } else { error() }),
                // `struct inet_diag_msg`: family, state, two more bytes, then the ports and the addresses, and the number at 68.
                _ if message.len() < 72 => return Err(EIO),
                _ => {
                    // One in a later part: the walk was cut before it.
                    is_whole &= part == 0;
                    let word = |from: usize| <[u8; 4]>::try_from(&message[from..from + 4]).unwrap_or_default();
                    let ip: IpAddr = match c_int::from(message[0]) {
                        AF_INET => Ipv4Addr::from(word(8)).into(),
                        AF_INET6 => Ipv6Addr::from(<[u8; 16]>::try_from(&message[8..24]).unwrap_or_default()).into(),
                        _ => return Err(EIO),
                    };
                    let (inode, at_port) = (u32::from_ne_bytes(word(68)), u16::from_be_bytes([message[4], message[5]]));
                    // The kernel asks for the port too, and a kernel that did not would give the listeners of each port.
                    if message[1] == TCP_LISTEN && at_port == port {
                        let address = SocketAddr::new(ip.to_canonical(), at_port);
                        all.push(Socket { inode: inode.into(), address, takes_calls: true });
                    }
                }
            }
            at += (length + 3) & !3;
        }
        if got == 0 {
            return Err(EIO);
        }
    }
    Err(EIO)
}

/// The kernel's numbers of the sockets that have this abstract Unix address, and whether each takes calls.
pub fn abstracts(tables: &Path, name: &[u8]) -> Result<Vec<(u64, bool)>, i32> {
    if name.contains(&b'\n') {
        return Err(EIO); // the table can not show it
    }
    // The kernel writes each zero byte of the name as `@`, the first of them too.
    let name: Vec<u8> = [0].iter().chain(name).map(|byte| if *byte == 0 { b'@' } else { *byte }).collect();
    let read = |row: &[u8]| {
        // Num: RefCount Protocol Flags Type St Inode Path. Spaces fill up the number of the inode, and a path can have some.
        let (mut words, mut rest) = ([&b""[..]; 7], row);
        for word in &mut words {
            rest = rest.trim_ascii_start();
            (*word, rest) = rest.split_at(rest.iter().position(|byte| *byte == b' ').unwrap_or(rest.len()));
        }
        // The rest of a name with a line's end in it is no row.
        let Some(inode) = std::str::from_utf8(words[6]).ok().and_then(|word| word.parse().ok()) else {
            return Ok(Row::Other);
        };
        let address = rest.strip_prefix(b" ").unwrap_or(rest).to_vec();
        Ok(Row::Socket(Socket { inode, address, takes_calls: words[3] == b"00010000" || words[4] == b"0002" }))
    };
    let there = sockets(|| Rows::open(&tables.join("unix"), ALL), read)?;
    Ok(there.into_iter().filter(|one| one.address == name).map(|one| (one.inode, one.takes_calls)).collect())
}

/// A socket as a table shows it.
#[derive(Clone, Debug, PartialEq, Eq)]
struct Socket<A> {
    /// The kernel's number for it.
    inode: u64,
    /// The address that it has.
    address: A,
    /// Whether it takes a call from everybody.
    takes_calls: bool,
}

impl<A: Clone> Socket<A> {
    /// What tells it from every other one, and from itself with another address.
    fn key(&self) -> (u64, A) {
        (self.inode, self.address.clone())
    }
}

/// What a row of a table is.
enum Row<A> {
    Socket(Socket<A>),
    Other,
    /// No socket comes any more that matters.
    End,
}

/// How often to look at a table that changes all the time.
const LOOKS: usize = 10;

/// The sockets of a table, and each one that stays open meanwhile is among them. `EAGAIN` where nobody can say so.
///
/// The kernel makes the text of a table anew at each read, and finds its place again by a count of the sockets that it has
/// shown: of the whole table (`udp_seq_start`), or of one part of it (`tcp_seek_last_pos`, `unix_from_bucket`). When one of
/// those has closed since, it passes over another one that stays. It promises nothing for a table that took several reads,
/// so a table counts only in one of two cases:
///
/// - The kernel gave all of it in one read. It then goes through each part once, and nobody can close or open one there
///   meanwhile.
/// - No socket is in it twice, and a second look still shows each of them. For the kernel passes over no more sockets than it
///   has shown. If one that it did not show was among those, then one that it did show was gone, and the second look lacks
///   that one. (Not where a socket stops to listen and listens again between the looks.)
fn sockets<F: Read, A: Clone + Eq + Hash>(
    open: impl Fn() -> Result<Rows<F>, i32>,
    read: impl Fn(&[u8]) -> Result<Row<A>, i32>,
) -> Result<Vec<Socket<A>>, i32> {
    let mut before: Vec<Socket<A>> = Vec::new();
    for _ in 0..LOOKS {
        let mut rows = open()?;
        let mut now = Vec::new();
        let mut unseen: HashSet<(u64, A)> = before.iter().map(Socket::key).collect();
        let is_twice = unseen.len() < before.len();
        rows.next()?.ok_or(EIO)?; // the heading
        while let Some(row) = rows.next()? {
            match read(&row)? {
                Row::Socket(one) => {
                    if unseen.remove(&one.key()) && unseen.is_empty() && !is_twice {
                        return Ok(before);
                    }
                    now.push(one);
                }
                Row::Other => {}
                Row::End => break,
            }
        }
        // Where it has shown none, it has passed over none.
        if rows.is_whole || now.is_empty() {
            return Ok(now);
        }
        before = now;
    }
    Err(EAGAIN)
}

/// More than the kernel gives in one read.
const ALL: usize = 1 << 16;

/// The rows of a table, read a piece at a time.
struct Rows<F> {
    file: F,
    /// How many bytes to ask for at once.
    piece: usize,
    text: Vec<u8>,
    /// Where the next row begins in the text.
    next: usize,
    /// The first read gave the whole table.
    is_whole: bool,
}

impl Rows<File> {
    fn open(at: &Path, piece: usize) -> Result<Self, i32> {
        open(at.as_os_str().as_encoded_bytes()).map(|open| Rows::of(open.file, piece))
    }
}

impl<F: Read> Rows<F> {
    fn of(file: F, piece: usize) -> Self {
        Self { file, piece, text: Vec::new(), next: 0, is_whole: false }
    }

    fn next(&mut self) -> Result<Option<Vec<u8>>, i32> {
        loop {
            let rest = &self.text[self.next..];
            if let Some(length) = rest.iter().position(|byte| *byte == b'\n') {
                let row = rest[..length].to_vec();
                self.next += length + 1;
                return Ok(Some(row));
            }
            if self.is_whole {
                return Ok(None);
            }
            let had = self.text.len();
            self.text.resize(had + self.piece, 0);
            let got = self.file.read(&mut self.text[had..]).map_err(|error| error.raw_os_error().unwrap_or(EIO))?;
            self.text.truncate(had + got);
            if got == 0 {
                return Ok(None);
            }
            self.is_whole = had == 0 && got < self.piece && has_room(got);
        }
    }
}

/// Whether a read that gave so many bytes ended because no row was left. Linux stops also where the next row does not fit
/// into a page (`seq_read_iter`), and no row of these tables has more than 256 bytes. gVisor makes the whole table at once
/// and gives as much as was asked for, so there more than a page is no stop either.
fn has_room(got: usize) -> bool {
    static PAGE: std::sync::LazyLock<usize> =
        std::sync::LazyLock::new(|| usize::try_from(unsafe { libc::sysconf(libc::_SC_PAGESIZE) }).unwrap_or(4096));
    got < *PAGE - 256 || (got > *PAGE && !*LISTENERS_FIRST)
}

/// `0100007F:1F90`: the address in 32-bit words of this machine's order, then the port.
fn address(s: &str) -> Option<SocketAddr> {
    let (ip, port) = s.split_once(':')?;
    let words: Vec<[u8; 4]> = (0..ip.len() / 8)
        .map(|i| u32::from_str_radix(&ip[i * 8..i * 8 + 8], 16).ok().map(u32::to_ne_bytes))
        .collect::<Option<_>>()?;
    let ip: IpAddr = match words.len() {
        1 => words[0].into(),
        4 => <[u8; 16]>::try_from(words.concat()).ok()?.into(),
        _ => return None,
    };
    Some(SocketAddr::new(ip.to_canonical(), u16::from_str_radix(port, 16).ok()?))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::cell::{Cell, RefCell};
    use std::net::{TcpListener, TcpStream, UdpSocket};

    fn inode(fd: i32) -> u64 {
        let l = std::fs::read_link(format!("/proc/self/fd/{fd}")).unwrap();
        l.to_str().unwrap()[8..].trim_end_matches(']').parse().unwrap()
    }

    /// The tables of this process's network; sock_diag is asked too where `is_ours`.
    fn here(is_ours: bool) -> Tables {
        Tables { at: PathBuf::from("/proc/self/net"), is_ours, diag: Diag::Kernel }
    }

    #[test]
    fn finds_the_socket_that_would_answer() {
        for is_ours in [true, false] {
            finds_by(&here(is_ours));
        }
    }

    fn finds_by(tables: &Tables) {
        let _alone = crate::mem::STARTS.lock();
        let any = TcpListener::bind("0.0.0.0:0").unwrap();
        let port = any.local_addr().unwrap().port();
        let to = SocketAddr::from(([127, 0, 0, 1], port));
        let mine = vec![inode(any.as_raw_fd())];
        // Where others come and go all the time there is no answer, so it asks again.
        let listeners = |p, a| {
            let mut asked = std::iter::repeat_with(|| super::listeners(tables, p, a));
            asked.by_ref().take(1000).find(|found| *found != Err(EAGAIN)).unwrap_or(Err(EAGAIN))
        };
        assert_eq!(listeners(IPPROTO_TCP, to), Ok(mine.clone()));
        // An open connection to it changes nothing.
        let _c = TcpStream::connect(to).unwrap();
        assert_eq!(listeners(IPPROTO_TCP, to), Ok(mine));
        // The port of another protocol is another address.
        assert_eq!(listeners(IPPROTO_UDP, to), Ok(vec![]));
        let udp = UdpSocket::bind("127.0.0.1:0").unwrap();
        assert_eq!(listeners(IPPROTO_UDP, udp.local_addr().unwrap()), Ok(vec![inode(udp.as_raw_fd())]));
        drop(any);
        assert_eq!(listeners(IPPROTO_TCP, to), Ok(vec![]));
        // The very address wins over any address.
        let one = TcpListener::bind("127.0.0.1:0").unwrap();
        let at = one.local_addr().unwrap();
        assert_eq!(listeners(IPPROTO_TCP, at), Ok(vec![inode(one.as_raw_fd())]));
        if let Ok(six) = TcpListener::bind("[::]:0") {
            let at = SocketAddr::from(([127, 0, 0, 1], six.local_addr().unwrap().port()));
            assert_eq!(listeners(IPPROTO_TCP, at), Ok(vec![inode(six.as_raw_fd())]));
        }
        let at = |ip: &str| SocketAddr::new(ip.parse().unwrap(), 1);
        assert!(is_here(at("127.0.0.1")) && !is_here(at("192.0.2.1")) && !is_here(at("2001:db8::1")));
        assert_eq!((has_address(at("127.0.0.1")), has_address(at("192.0.2.1"))), (Ok(true), Ok(false)));
    }

    /// The listeners of TCP at this port by the tables, asked again where others came and went meanwhile.
    fn by_tables(port: u16, with_four: bool) -> Result<Vec<Socket<SocketAddr>>, i32> {
        let mut asked = std::iter::repeat_with(|| on_port(&here(false), IPPROTO_TCP, port, with_four));
        asked.by_ref().take(1000).find(|found| *found != Err(EAGAIN)).unwrap_or(Err(EAGAIN)).map(sorted)
    }

    fn sorted(mut all: Vec<Socket<SocketAddr>>) -> Vec<Socket<SocketAddr>> {
        all.sort_by_key(|one| one.inode);
        all
    }

    /// Where sock_diag shows the recorder's own listener, it gives what the tables give: for listeners of another user, at each
    /// address of this machine, of IPv4 and IPv6, of IPv6 alone, and of IPv6 that takes IPv4 too.
    #[test]
    fn sock_diag_gives_what_the_tables_give() {
        if !has_sock_diag() {
            return println!("sock_diag not tried: this kernel does not show the listeners over sock_diag");
        }
        let _alone = crate::mem::STARTS.lock();
        let (first, second) = (shared(AF_INET), shared(AF_INET));
        let port = listen_at(&first, "127.0.0.1:0".parse().unwrap());
        listen_at(&second, SocketAddr::from(([127, 0, 0, 1], port)));
        let mut held = vec![first, second];
        // At each address of this machine, at each address of a family, and of IPv6 alone.
        let mut at: Vec<SocketAddr> = ["0.0.0.0:0", "[::]:0", "[::1]:0"].iter().map(|at| at.parse().unwrap()).collect();
        at.extend(addresses().into_iter().map(|ip| SocketAddr::new(ip, 0)));
        let mut ports = vec![port];
        for at in at {
            for only_six in [false, true].into_iter().take(1 + usize::from(at.is_ipv6())) {
                let one = shared(if at.is_ipv4() { AF_INET } else { AF_INET6 });
                if only_six {
                    let on: c_int = 1;
                    unsafe { setsockopt(one.as_raw_fd(), IPPROTO_IPV6, IPV6_V6ONLY, (&raw const on).cast(), 4) };
                }
                let Some(port) = listen_on(&one, at) else {
                    println!("no listener at {at}, IPv6 alone: {only_six}");
                    continue;
                };
                ports.push(port);
                held.push(one);
            }
        }
        // And each one that anybody else has in this network, as a database of another user beside the tests.
        let mut others = 0;
        for table in ["tcp", "tcp6"] {
            let text = std::fs::read_to_string(format!("/proc/self/net/{table}")).unwrap_or_default();
            for row in text.lines().skip(1) {
                let words: Vec<&str> = row.split_ascii_whitespace().collect();
                let Some(at) = words.get(1).and_then(|at| address(at)).filter(|_| words.get(3) == Some(&"0A")) else {
                    continue;
                };
                others += usize::from(words.get(7).is_some_and(|uid| *uid != unsafe { libc::geteuid() }.to_string()));
                ports.push(at.port());
            }
        }
        ports.sort_unstable();
        ports.dedup();
        println!(
            "sock_diag compared at {} ports, {} listeners of ours, {others} of another user",
            ports.len(),
            held.len()
        );
        for port in ports {
            for with_four in [true, false] {
                // Other tests open and close listeners meanwhile, so it asks again where the two differ.
                let ask = || (by_diag(port, with_four, Diag::Kernel).map(sorted), by_tables(port, with_four));
                let (diag, tables) =
                    std::iter::repeat_with(ask).take(5).find(|(one, other)| one == other).unwrap_or_else(ask);
                assert_eq!(diag, tables, "port {port}, with IPv4: {with_four}");
                // The same by on_port, against an answer of sock_diag at the same time.
                let same = || {
                    on_port(&here(true), IPPROTO_TCP, port, with_four).map(sorted)
                        == by_diag(port, with_four, Diag::Kernel).map(sorted)
                };
                assert!(
                    std::iter::repeat_with(same).take(5).any(|is| is),
                    "port {port}, with IPv4: {with_four}: on_port"
                );
            }
        }
        assert_eq!(by_diag(port, true, Diag::Kernel).map(|all| all.len()), Ok(2), "both that share the port");
        // One that comes between two questions is in the second answer.
        let comes = TcpListener::bind("127.0.0.1:0").unwrap();
        let later = comes.local_addr().unwrap();
        drop(comes);
        assert_eq!(listeners(&here(true), IPPROTO_TCP, later), Ok(vec![]));
        let comes = TcpListener::bind(later).unwrap();
        assert_eq!(listeners(&here(true), IPPROTO_TCP, later), Ok(vec![inode(comes.as_raw_fd())]));
    }

    /// Where sock_diag is refused, lacks its module, or says nobody to each question, the recorder does not believe it, and the
    /// tables give the answer.
    #[test]
    fn a_kernel_that_gives_no_answer_is_not_believed() {
        let _alone = crate::mem::STARTS.lock();
        let one = TcpListener::bind("127.0.0.1:0").unwrap();
        let (at, mine) = (one.local_addr().unwrap(), inode(one.as_raw_fd()));
        let mut wrong = Vec::new();
        for diag in [Diag::Deaf, Diag::Refused, Diag::Missing] {
            let tables = Tables { diag, ..here(true) };
            let mut asked = std::iter::repeat_with(|| listeners(&tables, IPPROTO_TCP, at));
            let found = asked.by_ref().take(1000).find(|found| *found != Err(EAGAIN));
            if shows_own(diag) || found != Some(Ok(vec![mine])) {
                wrong.push(format!("{diag:?}: believed {}, found {found:?}", shows_own(diag)));
            }
        }
        assert!(wrong.is_empty(), "the listener is {mine}: {wrong:?}");
        if has_sock_diag() {
            // The kernel's own answer for a protocol without a module: an error, and never "nobody".
            assert_eq!(dump(AF_INET, at.port(), Diag::Missing), Err(ENOENT));
            assert_eq!(dump(AF_INET6, at.port(), Diag::Missing), Err(ENOENT));
        } else {
            println!("sock_diag not tried: this kernel does not show the listeners over sock_diag");
        }
    }

    /// An answer in more than one part, or with a first part larger than the kernel makes for a whole walk, is none: the tables
    /// give it.
    #[test]
    fn an_answer_that_can_be_cut_is_no_answer() {
        if !has_sock_diag() {
            return println!("sock_diag not tried: this kernel does not show the listeners over sock_diag");
        }
        let _alone = crate::mem::STARTS.lock();
        // 24 make one part of 2 to 3.4 KiB, 60 make more parts.
        for many in [24, 60] {
            let first = shared(AF_INET);
            let port = listen_at(&first, "127.0.0.1:0".parse().unwrap());
            let mut all = vec![first];
            all.extend((1..many).map(|_| shared(AF_INET)));
            for one in &all[1..] {
                listen_at(one, SocketAddr::from(([127, 0, 0, 1], port)));
            }
            assert_eq!(dump(AF_INET, port, Diag::Kernel).map(|all| all.len()), Err(EAGAIN), "{many}");
            assert_eq!(by_tables(port, true).map(|all| all.len()), Ok(many), "{many}");
            let mut asked = std::iter::repeat_with(|| on_port(&here(true), IPPROTO_TCP, port, true));
            let found = asked.by_ref().take(1000).find(|found| *found != Err(EAGAIN));
            assert_eq!(found.map(|all| all.map(|all| all.len())), Some(Ok(many)), "{many}");
        }
    }

    /// Whether this kernel has sock_diag for TCP: where it refuses the socket or has no module, the tables answer, and the tests of
    /// sock_diag are not tried. Where it answers, the control has to pass, or nothing here would ask sock_diag.
    fn has_sock_diag() -> bool {
        let refused = [ENOENT, EPERM, libc::EACCES, libc::EPROTONOSUPPORT, libc::EAFNOSUPPORT];
        if dump(AF_INET, 1, Diag::Kernel).is_err_and(|error| refused.contains(&error)) {
            return false;
        }
        assert!(shows_own(Diag::Kernel), "sock_diag answers, and its answer lacks the recorder's own listener");
        true
    }

    /// A socket of TCP that shares its port with others of the same user.
    fn shared(family: i32) -> OwnedFd {
        let one = stream(family);
        let on: c_int = 1;
        unsafe { setsockopt(one.as_raw_fd(), libc::SOL_SOCKET, libc::SO_REUSEPORT, (&raw const on).cast(), 4) };
        one
    }

    /// The addresses of this machine but loopback and those of one link.
    fn addresses() -> Vec<IpAddr> {
        let mut all = Vec::new();
        let mut first: *mut libc::ifaddrs = std::ptr::null_mut();
        if unsafe { libc::getifaddrs(&raw mut first) } != 0 {
            return all;
        }
        let mut next = first;
        while let Some(one) = unsafe { next.as_ref() } {
            let ip = match unsafe { one.ifa_addr.as_ref() }.map(|at| c_int::from(at.sa_family)) {
                Some(AF_INET) => {
                    Some(IpAddr::from(unsafe { *one.ifa_addr.cast::<sockaddr_in>() }.sin_addr.s_addr.to_ne_bytes()))
                }
                Some(AF_INET6) => Some(IpAddr::from(unsafe { *one.ifa_addr.cast::<sockaddr_in6>() }.sin6_addr.s6_addr)),
                _ => None,
            };
            all.extend(
                ip.filter(|ip| !ip.is_loopback() && !matches!(ip, IpAddr::V6(ip) if ip.is_unicast_link_local())),
            );
            next = one.ifa_next;
        }
        unsafe { libc::freeifaddrs(first) };
        all
    }

    /// Lets the socket listen at this address, and gives its port.
    fn listen_on(one: &OwnedFd, at: SocketAddr) -> Option<u16> {
        let mut to: sockaddr_in6 = unsafe { std::mem::zeroed() };
        let length = match at {
            SocketAddr::V4(at) => {
                let four = (&raw mut to).cast::<sockaddr_in>();
                unsafe { (*four).sin_family = AF_INET as _ };
                unsafe { (*four).sin_addr.s_addr = u32::from_ne_bytes(at.ip().octets()) };
                size_of::<sockaddr_in>()
            }
            SocketAddr::V6(at) => {
                (to.sin6_family, to.sin6_addr.s6_addr) = (AF_INET6 as _, at.ip().octets());
                size_of::<sockaddr_in6>()
            }
        };
        let mut length = length as libc::socklen_t;
        let is_made = unsafe {
            bind(one.as_raw_fd(), (&raw const to).cast(), length) == 0
                && libc::listen(one.as_raw_fd(), 8) == 0
                && libc::getsockname(one.as_raw_fd(), (&raw mut to).cast(), &raw mut length) == 0
        };
        // The port is at the same place in both forms of an address.
        is_made.then_some(u16::from_be(to.sin6_port))
    }

    fn stream(family: i32) -> OwnedFd {
        unsafe { OwnedFd::from_raw_fd(socket(family, SOCK_STREAM | SOCK_CLOEXEC, 0)) }
    }

    /// Lets the socket listen at this address of IPv4, and gives its port.
    fn listen_at(one: &OwnedFd, at: SocketAddr) -> u16 {
        let SocketAddr::V4(at) = at else { panic!("{at}") };
        let mut to: sockaddr_in = unsafe { std::mem::zeroed() };
        (to.sin_family, to.sin_port) = (AF_INET as _, at.port().to_be());
        to.sin_addr.s_addr = u32::from_ne_bytes(at.ip().octets());
        let mut length = size_of::<sockaddr_in>() as libc::socklen_t;
        unsafe {
            assert_eq!(bind(one.as_raw_fd(), (&raw const to).cast(), length), 0, "{at}");
            assert_eq!(libc::listen(one.as_raw_fd(), 8), 0);
            libc::getsockname(one.as_raw_fd(), (&raw mut to).cast(), &raw mut length);
        }
        u16::from_be(to.sin_port)
    }

    #[test]
    fn few_sockets_are_a_port_left() {
        let tables = std::env::temp_dir().join(format!("observer-ports-{}", std::process::id()));
        std::fs::create_dir_all(&tables).unwrap();
        for (used, closed, is_sure) in [(9, 9, Ok(true)), (40000, 9, Ok(false)), (9, 40000, Ok(false))] {
            // `inuse` lacks a socket that has a port and nothing else, and `alloc` has those of each other network too.
            let text = format!(
                "sockets: used {used}\nTCP: inuse 4 orphan 0 tw {closed} alloc 40000 mem 1\nUDP: inuse 3 mem 2\n"
            );
            std::fs::write(tables.join("sockstat"), text).unwrap();
            assert_eq!(has_ports(&tables), is_sure, "{used} and {closed}");
        }
        std::fs::write(tables.join("sockstat"), "another shape").unwrap();
        assert_eq!(has_ports(&tables), Err(EIO));
        std::fs::remove_dir_all(&tables).unwrap();
        assert_eq!(has_ports(&tables), Ok(true));
    }

    /// A table as the kernel gives it. At each read it finds its place by the count of what it has shown, and it gives no
    /// more than a page. After each read `goes_on` lets others come and go.
    struct Table<'a> {
        there: &'a RefCell<Vec<u64>>,
        goes_on: &'a dyn Fn(&mut Vec<u64>),
        place: usize,
    }

    impl Read for Table<'_> {
        fn read(&mut self, into: &mut [u8]) -> std::io::Result<usize> {
            let mut got = 0;
            while got < into.len() && got + 128 < 4096 {
                let row = match self.place {
                    0 => "the heading".to_owned(),
                    place => match self.there.borrow().get(place - 1) {
                        Some(inode) => inode.to_string(),
                        None => break,
                    },
                };
                into[got..got + 128].copy_from_slice(format!("{row:127}\n").as_bytes());
                (got, self.place) = (got + 128, self.place + 1);
            }
            (self.goes_on)(&mut self.there.borrow_mut());
            Ok(got)
        }
    }

    #[test]
    fn one_that_stays_is_in_each_list_that_counts() {
        const STAYS: u64 = 1_000_000;
        let read = |row: &[u8]| {
            let inode = std::str::from_utf8(row).unwrap().trim().parse().unwrap();
            Ok(Row::Socket(Socket { inode, address: (), takes_calls: true }))
        };
        let (mut lists, mut without, mut first_lacks) = (0, 0, 0);
        for seed in 0..600_u64 {
            // The same numbers in each run.
            let state = Cell::new(seed * 2 + 1);
            let below = |end: usize| {
                state.set(state.get().wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1));
                usize::try_from(state.get() >> 33).unwrap() % end
            };
            let seldom = [1, 10, 100][below(3)];
            let piece = [128, ALL][below(2)];
            let mut all: Vec<u64> = (1..=1 + below(70) as u64).collect();
            all.insert(below(all.len() + 1), STAYS);
            let (there, new) = (RefCell::new(all), Cell::new(1000));
            let goes_on = |there: &mut Vec<u64>| {
                if below(seldom) == 0 {
                    let gone = below(there.len());
                    if there[gone] != STAYS {
                        there.remove(gone);
                    }
                    new.set(new.get() + 1);
                    there.insert(below(there.len() + 1), new.get());
                }
            };
            let open = || Ok(Rows::of(Table { there: &there, goes_on: &goes_on, place: 0 }, piece));
            // One look alone, to show that this table can lack the one that stays.
            let (mut rows, mut is_shown) = (open().unwrap(), false);
            rows.next().unwrap();
            while let Some(row) = rows.next().unwrap() {
                is_shown |= matches!(read(&row), Ok(Row::Socket(one)) if one.inode == STAYS);
            }
            first_lacks += usize::from(!is_shown);
            match sockets(open, read) {
                Ok(found) => {
                    let times = found.iter().filter(|one| one.inode == STAYS).count();
                    assert_eq!(times, 1, "seed {seed}, pieces of {piece}, a change at one read in {seldom}");
                    lists += 1;
                }
                Err(error) => {
                    assert_eq!(error, EAGAIN);
                    without += 1;
                }
            }
        }
        assert!(first_lacks > 20 && lists > 200 && without > 20, "{first_lacks} {lists} {without}");
    }
}
