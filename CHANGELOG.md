# Changelog

All notable changes to ducknetview. Versions are the value of
`internal/version/version.go`, which the Makefile, `build-deb.sh` and
`DEBIAN/control` all read.

## Unreleased

Fixes from a review pass and a run against a busy real host (1 CPU, ~1300
TCP connections from P2P daemons, a Docker container in its own namespace).

### Inbound and outbound

On a server most connections are peers arriving, not the host reaching out,
and nothing told the two apart. A TCP connection is now classified by whether
its local endpoint is one of the host's listeners (in the same network
namespace; an exact bind wins over a wildcard, as in the kernel).

- **DIR column** on the Connections tab (`in` / `out`, `-` for UDP, which has
  no accept), **`D`** to filter to either, saved in the config
  (`conn_dir_filter`) and in views. The detail overlay spells it out.
- **CLIENTS column** on the Ports tab: established connections each TCP
  listener is serving, sortable.
- **`new_destination` is outbound only.** Peers connecting in are clients of a
  service, not destinations. On the test host (a P2P node, which also opens
  many genuine outbound connections) running old and new side by side, this
  cut the event from 121 to 44 a minute; on a plain web server, where nearly
  every peer is a visitor, the cut is far larger. UDP, whose direction is
  unknown, is still reported.
- The Overview's security line says how many public connections are outbound.
- `--json` carries `Direction` and `Clients`; snapshots from older versions are
  classified when loaded. New series `ducknetview_connections_by_direction` and
  `ducknetview_listener_clients`.

### Top sources per listener

The detail overlay of a TCP listener lists who is connected to it, busiest
first: each remote address with its connections in any state (a flood shows
as handshakes and teardowns, not established sessions) and how many are
established, then the /24 or /64 subnets that gather several addresses. The
totals agree with CLIENTS. `ducknetview_listener_source_connections` exports
each listener's five busiest sources; a source with one connection is left
out, so a public server does not grow a series per visitor.

`ducknetview_listener_clients` gains a `netns` label: two containers running
the same service on the same address produced duplicate series, which makes
Prometheus reject the whole scrape.

### IPv6 addresses are bracketed

`:::22` and `::1:8080` are now `[::]:22` and `[::1]:8080`. Unbracketed, an
IPv6 endpoint could not be read reliably: `::1:8080` is also a valid address
with its port missing. This changes the `Local`, `Remote` and `Published`
fields of `--json` and the `local` label of the listener metrics. Snapshots
written by older versions (including a remote host's over `ssh://`) and saved
baselines are converted when read, so `--diff` and `--check-baseline` across
the upgrade do not report every IPv6 socket as changed.

### Daemon CPU

On the test host `--daemon` used 20% of its one CPU; it now uses about 4%
(CPU profile over 90 s, same host, same load).

- A headless session filtered, sorted and laid out every table after every
  poll, and built a full frame for a renderer that does not exist. It now
  does neither — about two thirds of the cost.
- The connection filters were value methods on the (large) model, so it was
  copied for every row, several times per poll. They take a pointer now,
  which speeds up the TUI's filtering as well.
- The socket enumeration read every process's UIDs from `/proc/<pid>/status`,
  which nothing used.

### Correctness

- **Unix sockets were counted as network connections.** The enumeration asked
  gopsutil for `"all"`, which includes AF_UNIX; they were never shown but were
  added to each process's connection count. systemd ranked with 36
  "connections" for 2 inet sockets, and unix-socket churn could trip
  `conn_growth`. Only inet sockets are enumerated now.
- **`sock_diag` counters could be silently lost.** The dump stopped after 512
  reads (~47k sockets per family) without saying so, and asked for TIME_WAIT
  sockets, which carry no counters but used up that budget. TIME_WAIT is no
  longer requested and the cap is far higher. Each family's request now has its
  own netlink sequence number and stale replies are skipped, and a container's
  two families use separate sockets, so an aborted IPv4 dump can no longer
  swallow the IPv6 one. `EINTR` (SIGWINCH on a resize) is retried.
- **Two overlapping socket polls** could complete out of order on a slow host
  and count the same bytes twice into the session totals. One runs at a time.
- **Alert keys used the reverse-DNS name**, so a PTR reply arriving mid-breach
  re-fired the alert and later "cleared" one still in progress.

### TUI

- **A frame taller or wider than the terminal** (any tab below ~30×8) scrolled
  the screen and left it garbled even after the window grew back. Frames are
  now clipped to the window.
- **Reverse DNS froze the TUI on hosts with many peers**: one goroutine and
  query per remote at once, and a full table re-render per reply — minutes of
  no input on the test host. Lookups go out in batches of 64 with 8 in flight,
  and the table is re-rendered once per batch.
- **Filtering was quadratic** in the number of sockets (a namespace check per
  row scanned every socket); 20 000 rows filter in ~0.15 s instead of ~3 s.

### Daemon and exporter

- **Invalid UTF-8 in a process name broke every scrape.** Any local user can
  name a process with arbitrary bytes; label values are now sanitised.
- **A stuck update loop hung `/metrics`**, because `Program.Send` blocks
  before the fallback timeout could apply. The request is sent asynchronously
  and a scrape falls back to sampling as documented.
- **The new-destination set grew without bound** for the life of the daemon
  (~1400 remotes in nine minutes on the test host). It is capped and pruned to
  what is still connected.
- **`--on-alert` was never told an alert had cleared.** The `_cleared` event of
  a breach that ran the hook now runs it too, with `DNV_EVENT_LEVEL=info`.
- **A timed-out hook left its children running.** The hook runs in its own
  process group and the whole group is killed (Unix).
- **The event log is created `0600`**, not world-readable: it names every
  remote and process the host talks to.

### A second pass: hostile input, packaging and documentation

Found by running the whole tool against a real VPS rather than a fixture.

#### Fixed

- **Loopback traffic is no longer counted as data used.** The session totals,
  the daily usage history (`--usage`) and `--top` booked every byte of a
  transfer to `127.0.0.1` / `::1`, and — because the kernel reports a loopback
  socket on both ends — booked it twice, once received and once sent. A host
  running tor, i2pd, a database or a local proxy showed its own chatter as the
  biggest talker, and a 40 MiB local copy recorded as 41 MiB received plus
  36 MiB sent. Traffic to a loopback address is now left out of those three;
  per-process rates and the alert rules still see it, since a process
  saturating a local socket is worth knowing about.
- **A misspelt `--tab` is a usage error in every mode.** Only the TUI looked at
  it, so `ducknetview --once --tab prots` quietly ignored the typo and exited
  `0`, contradicting the documented exit code `2`. It is now rejected before
  any mode runs.

- **Process names and command lines can no longer drive the terminal.** A
  process's name and command line are chosen by whoever runs it, and were
  drawn as they came: a process called `x<ESC>]0;…<BEL>` retitled the window of
  anyone watching, `<ESC>[2J` in an argument cleared their screen, and the same
  bytes went into `--once`, the CSV export and the Prometheus labels. The
  daemon's log already escaped them; nothing else did. Names, users, units,
  container ids, command lines and reverse-DNS names are now escaped (`\x1b`,
  `\n`) where they are read, and everything in a snapshot loaded with `--from`
  or fetched over `ssh://` is escaped on the way in, so a hostile remote host
  or an edited file cannot do it either. The text stays visible, so a strange
  name is noticed rather than hidden. C0 and C1 controls, invalid UTF-8 and
  the bidirectional overrides that make `exe.txt` read as `txt.exe` are covered.
  `--json` therefore carries the escaped spelling of such a name.
- **`--log-events` follows the file when something else rotates it.** The
  daemon holds its log open, so a `logrotate` that renamed or removed it left
  the daemon appending to a file nobody could see, and every later event was
  lost silently. The path is now compared with the open file (once a second at
  most) and reopened when they differ.
- **An unknown `--view` is a usage error in every mode**, as the README and the
  man page both said it was. Only the TUI checked it, so `--once --view nope`
  exited `0`; `--tab` had the same hole and was fixed first.
- **The packaged unit no longer retries a bad config for ever.** It runs
  `--check-config` before starting and refuses a config that fails it — but
  with `Restart=on-failure` systemd then tried again every five seconds without
  end. It now gives up after five attempts in two minutes
  (`systemctl reset-failed ducknetview` after fixing the file).
- **Documentation corrected against the code and a real host.** The README said
  there were seven alert rules (there are ten), that a key name no key produces
  "is not detected" (it is now), and nothing about cross-compiling, the hook's
  process-group kill, the event log following a rotation, or names being
  escaped; the man page is brought up to date alongside, and the README now says how the DIR column is worked out and the one thing that fools it (an outbound socket deliberately bound to a listener's own port reads as `in`). Tests now fail when
  the README's numbers, key tables, config table, column list, JSON examples or
  description of the systemd unit drift from the code.
- **The amd64 `.deb` crashed on any systemd host with a different glibc than
  the build machine.** It was linked statically against the build host's glibc
  with cgo on, so its user lookup (`getpwuid_r`) loaded the target's NSS
  modules — `libnss_systemd`, on every systemd host — into a libc that did not
  match them, and the binary died with `SIGFPE` in every mode that reads the
  host (`--once`, `--json`, `--top`, `--metrics`, the TUI, the daemon); only
  `--check-config` and `--version` survived. Found by running the package built
  on Ubuntu 24.04 on 26.04. Every package is now built with `CGO_ENABLED=0`,
  as the arm64 one already was, which depends on nothing the target provides
  and halves the size (8.0 MB to 4.0 MB). CI now unpacks the package and runs
  the binary it contains. The build scripts' shebang is `#!/usr/bin/env bash`
  (`/bin/env` is not a path every system has).
- **An owner with no name is shown as its uid, not left blank.** The pure-Go
  user lookup reads `/etc/passwd` only, so a systemd `DynamicUser` or an LDAP
  account has no name there, and an empty USER cell reads as an unknown
  process. It now shows the number, as `ps` does.
- **A second process listening on the same address was invisible.** Listening
  sockets that share an address (`SO_REUSEPORT`) are returned as one row by the
  socket enumeration, so a process that bound a service's port this way — a
  known way to take a share of its connections — never appeared; `ss` showed
  two listeners and the Ports tab one. The row now carries how many listening
  sockets the kernel reports on the address (`Sockets` in `--json`, a `Shared`
  line in the detail overlay). Only one owner can still be named.
- **A UTF-8 byte-order mark no longer makes a config disappear.** Notepad and
  other editors begin a saved file with one, `encoding/json` rejects it, and
  the loader ignored the whole file without a word to someone who could not see
  why. The config, `--check-config`, baseline files and snapshots now accept it.
- **A wrong clock no longer leaves permanent junk in the history.** A VM that
  booted with its clock years ahead left `usage.json` days dated 2030 that were
  never the oldest, so the 40-day trim kept them and dropped real days instead
  — and `--usage` listed them as the newest. `trend.json` had the same hole.
  Entries more than two days (usage) or two hours (trend) past the clock are
  dropped when the file is next written.
- **A result that could not be written exited `0`.** `ducknetview --json >
  snapshot.json` on a full disk (or any write error on stdout) left a truncated
  file, said nothing and exited `0`, so a script went on to diff or archive an
  incomplete snapshot. Every non-interactive mode now writes through one
  checked writer: a failed write prints the reason and exits `2`. `| head`
  still ends the process with `SIGPIPE`, as a shell user expects, and the
  daemon's event echo is deliberately not covered — it outlives its stdout.
- **A symlinked config was replaced by a regular file.** The atomic write
  renamed a temp file over the path, so a config managed by home-manager, stow
  or a dotfiles repo lost its link and the managed copy never saw the change.
  The write now goes to what the link points at.
- **A failed save was invisible.** The config is rewritten on nearly every
  keypress and the error was discarded, so a read-only or full config directory
  looked exactly like a working one until the next launch came up with the old
  settings; and a config that could not be read (and is therefore left alone)
  dropped the whole session's changes without a word. The footer now says
  `settings not saved: …`. A daemon that cannot write its usage history says so
  once on stderr, as the event log already did.
- **Interface names, routes, neighbours, Wi-Fi and ASN names could drive the
  terminal.** The process-name escaping did not cover them: the kernel accepts
  any byte but `/`, `:` and white space in an interface name, and the Routes tab
  and neighbour table carry their own copy, read from `/proc` and netlink; AS
  names in an `asn_database` are third-party data. Only `--json` was safe, by
  accident of JSON escaping. All are escaped where they are read now.
- **`--check-config` called an unreadable config "no config file yet"** and
  exited `2`, hiding the real error. It now prints `cannot read the config file:
  …`.
- **`--from ssh://` is harder to confuse.** A login banner or MOTD before the
  JSON no longer breaks the session; a reply that is not a snapshot says what it
  began with instead of `invalid character 'W'`; a timeout says `no reply within
  20s` instead of `signal: killed`; a reply over 64 MiB is refused (a 60 MiB one
  took the TUI to 450 MB and kept it busy for many seconds); ssh's stderr is
  escaped before it reaches the status line; and a fetch still running when the
  TUI quits or is hung up is killed instead of being left behind with nothing to
  time it out.
- **`.gitignore` and `.dockerignore` are complete.** The CSV export (`e`)
  writes `ducknetview_<tab>_<timestamp>.csv` into the working directory — a
  list of the host's listeners, peers and process names — and nothing ignored
  it; neither did anything ignore `go test -c` output, profiles, the README's
  example snapshots, Windows builds or editor and OS files. `build/` was
  unanchored and would have hidden a source directory called `build` anywhere
  in the tree. The e2e image copies the whole tree (`COPY . .`) with no
  `.dockerignore`, so every run sent `.git` and every local package and
  cross-build to the daemon (66 MB here) and baked them into the image. Tests
  now check both files against what the tooling really writes and against what
  must never be hidden.
  A later pass added what a merge and the tool's own output leave behind:
  `*.orig` and `*.rej`, `--log-events` files (`*.jsonl`, `*.jsonl.1`) and
  `--metrics` textfiles (`*.prom`), which list the host's peers and processes.
- **The README and the manpage were checked against the code, line by line.**
  Corrected or added: the exit status for output that cannot be written, the
  five-second scrape cache (the manpage had it, the README did not), reverse-DNS
  batching, a Make targets table (nine of the seventeen targets were not
  mentioned anywhere), the Project layout (`Makefile`, `LICENSE`, `go.mod`,
  `go.sum`, `README.md` and both ignore files were missing) and `e2e/README.md`
  (`ipv6_test.go`, `entrypoint.sh` and two new rows). Tests now fail when a
  Makefile target, a tracked top-level file or an `e2e/` file is undocumented,
  when the scrape cache, the DNS batch size and timeout, the alert windows or
  the namespace cap differ from the text, and when the Go version in the
  README, `go.mod` and CI disagree.
- **`--check-config` and the settings overlay now reject impossible latency
  ports** (`1.2.3.4:99999`, `:0`), which looked valid and then showed as
  packet loss.
- **A key binding no keyboard can send is reported, and ignored.** `"copy":
  "zz"` passed the check, and because a rebound action gives up its default
  key it silently disabled the action. It is now flagged by `--check-config`
  and the default key is kept.

#### Added

- `make build-riscv64` and `make dist-riscv64` cross-build a static
  `linux/riscv64` binary (and a tarball with the man page and completions),
  e.g. for the LicheeRV Nano.

## 0.6.0 — 2026-10-21

A review pass, then the features it suggested.

### Host TCP health

Three signals about connections that go wrong where no socket table can show
them, all from data the probe layer was already reading or one file away from
it.

- **Accept queues.** The `sock_diag` dump already returned every listening
  socket with its accept-queue depth and backlog, and the tool threw both away.
  The Ports tab now has a QUEUE column (`waiting/backlog`, amber from half full,
  red near the limit, sortable by fill), the detail overlay gives the
  percentage, `ducknetview_listener_queue_ratio` and
  `ducknetview_listener_accept_queue` export it, and `alert_listen_queue_pct`
  raises `listen_queue` (and `listen_queue_cleared`). A full queue is a service
  that is not calling `accept()` fast enough, and once it is full the kernel
  drops new connections before the application ever sees them.
- **Host TCP counters** from `/proc/net/snmp` and `/proc/net/netstat`: listen
  overflows and drops, SYN cookies sent, retransmitted segments, retransmit
  timeouts, bad segments and resets sent. A Host TCP panel on the Overview
  lists the ones that are moving as per-minute rates, `--json` carries them
  under `tcp` (totals and per-second rates), `ducknetview_tcp_counter_total`
  exports them, and `alert_listen_drops_per_min` raises `listen_drops` (and
  `listen_drops_cleared`) — the one signal of connections refused before they
  became a row anywhere.
- **CLOSE_WAIT per process.** A socket the peer closed and the process never did
  sits in CLOSE_WAIT looking ordinary; a pile of them is the classic "never
  closes its sockets" bug on its way to running out of descriptors. The count is
  in the Processes detail overlay (summed for folded rows), in `--json` and the
  CSV export, and `alert_close_wait` raises `close_wait` (and
  `close_wait_cleared`).

All three thresholds are off by default and editable from the settings overlay
(`,`). Every piece is Linux-only and simply absent elsewhere.

### Containers' sockets are visible

Sockets were enumerated from `/proc/net/*`, which is ducknetview's own network
namespace — so a container on a bridge network, which has a namespace of its
own, showed nothing but the `docker-proxy` in front of its published port. The
CONTAINER column promised more than the tool could see. Processes are now
grouped by `/proc/<pid>/ns/net`, and each other namespace is enumerated through
one member's `/proc/<pid>/net/{tcp,tcp6,udp,udp6}` (no `setns` needed),
attributed to that namespace's processes. Rows carry a namespace label — the
container id, an `ip netns` name, or `netns:<inode>` — shown in a **NETNS**
column on the Ports and Connections tabs once there is more than one namespace,
and searchable, so typing a container id filters to it.

A container's `0.0.0.0:80` is not the host's: it is reachable only from the
host and its bridges unless the host forwards a port to it. Such a listener is
classed `netns` (amber, not orange) unless a `docker-proxy` publishes it, in
which case it takes the exposure of the host address and the detail overlay
says which. `ducknetview_listeners` gains `exposure="netns"`. Container
listeners are logged as events but kept out of the baseline: what a container
offers the network is the host port that publishes it, and container ids change
on every recreate.

Throughput inside a namespace needs `sock_diag` there, which needs `setns` and
so root (it is done on a locked OS thread that returns to its own namespace
before the dump runs). Without root those rows are shown without throughput,
and — like processes whose namespace other users' permissions hide — that is
recorded once per session as a `netns_limited` event. At most 32 namespaces
are scanned per poll, and the namespace map is built once per poll.


### Saved views (`V`)

Half the keys in the tool exist to narrow what is on screen, and getting back
to "the established TLS connections leaving over the VPN, busiest first" meant
pressing six of them in the right order, every session. A view is that whole
arrangement under a name: the tab, every per-tab search and the search mode,
every sort column and direction, the five quick filters, the interface filter,
the event level and the view toggles. `enter` applies one, `n` saves the
current screen, `d` deletes one, and `--view NAME` opens straight into one from
a shell alias or a unit file. A drill is deliberately not recorded — it points
at PIDs that will not exist next time.

### Alerts say when they stop

Every rule fired and then went quiet, so a pager driven by `--on-alert` was
paged and never cleared, and the event log recorded a beginning with no end.
The four sustained rules — throughput per process and per connection,
round-trip time, retransmits — and the link-error rule now raise a matching
`*_cleared` event once the subject has been back under its threshold for a
minute, including when the subject went away entirely because the transfer
finished or the process exited. `fanout` and `conn_growth` have no counterpart:
a burst is a moment rather than a state, and no single poll can know that a
scan has stopped.

### Processes and listeners name their systemd unit

A daemon's log said `pid 812 (nginx)`, and by the time anyone read it the PID
meant nothing. The unit — `nginx.service`, `session-2.scope`, or
`pipewire.service` under `user@1000.service` — comes from the same
`/proc/<pid>/cgroup` read that already finds the container id, so it costs
nothing. Processes and Ports gain a sortable, hideable UNIT column (key `unit`)
that appears only when some row has a unit, as CONTAINER does; the detail
overlay shows it, `/` searches it, the CSV export carries it, and
`listener_up`, `listener_down`, `listener_moved` and `throughput_process` name
it beside the PID. The innermost service or scope wins, slices are skipped, and
a container runtime's own scope is left to the CONTAINER column.

### Drift that predates the session is reported

The first poll is deliberately the "new listener" baseline, so a daemon
restarted onto a host that had been listening outside its saved baseline for a
week said nothing about it. With a baseline saved, the first poll now raises one
alert-level `baseline_drift` event listing the off-baseline listeners (five,
then "N more"), so `--on-alert` fires for it. One event rather than one per
listener: it is a single finding, and a pager should hear about it once.

### An IPv6-only host has a default route after all

`DefaultRoute` skipped IPv6 outright, so a host routing perfectly well over
IPv6 was told on the Overview that it "cannot reach anything off-link", and the
first-hop latency probe had nothing to measure. IPv4 is still preferred where
both exist; the Routes tab lists both families, and both first hops are now
probed (`gateway` and `gateway6`), since on a dual-stack host they are
frequently not the same box. A link-local next hop is probed with its zone
attached — `fe80::1%eth0` — without which it is not dialable at all.

### The Processes search covers the command line

A name says it is python; the arguments say which script. Forty rows called
`python3` were indistinguishable from the search box. The command line is
collected for the displayed processes, searchable, and shown in the detail
overlay — and deliberately never serialised: a `--json` snapshot gets piped
around, and an argument list can carry a password.

### Sockets with no owning process say so

Unprivileged, another user's sockets arrive with no PID at all, so the PROCESS
column is a dash and the row cannot be signalled. Nothing said why, which made
the tool look wrong rather than restricted. The Processes tab now says how
many, and the count is recorded once per session as an `attribution_limited`
event so a headless log explains its own gaps. Never shown to root, which can
see every `/proc` entry there is.

---

The review pass that preceded them. Five defects.

### An end-to-end suite, and the two overlay bugs it found

Everything the tool reports comes from a live host, and none of it could be
checked against a mock without the mock becoming a copy of the parser's own
assumptions. So there is now an `e2e/` suite that **runs inside a container
and treats that container as the host under test**: its network namespace is
its own, so the suite opens known sockets, moves a known number of bytes
across them, and asserts that the program reports them. It covers the netlink
byte counters and RTT against a real kernel, every non-interactive mode and
its exit code, the daemon end to end (polling, the event log, an alert hook,
the recovery event, the HTTP exporter, `SIGHUP`, a clean `SIGTERM`), and the
TUI itself driven on a real pseudo-terminal — a dozen ioctls rather than a
dependency. `make e2e`; nothing on the host machine is read or written.

Driving the real terminal immediately found two things no unit test would
have:

- **The help overlay was unreachable from the top.** It is around seventy
  lines and had no scrolling, so on any terminal shorter than that its title
  and its first two sections — Navigation and Actions — simply could not be
  read. It is a viewport now: `↑↓` scrolls it, any other key still closes it,
  the same contract the row-detail overlay has.
- **The views overlay could overflow too**, once enough views were saved. The
  list is windowed around the cursor, with "N more" markers above and below.

Union statement coverage across the two suites is 88.8%, and every function in
the codebase is now exercised by one of them — including `SignalProcess`,
which neither suite could safely reach before and which now gets a child
process of its own to kill.

### The keypress that opened a text field was typed into it

`n` in the new views overlay named every view "n…". The settings overlay, whose
structure it copied, has always had the same flaw: `space` on a threshold put a
space in front of whatever was typed next. Both now forward a key to the input
only when the field already had focus.

### A config it could not read was overwritten on quit

`loadConfig` reported "no usable config" for a missing file and for a corrupt
one with the same boolean, so a session that fell back to its defaults because
of one stray comma went on to write those defaults over the file on exit. The
watchlist, the seven alert thresholds, the key bindings, the latency targets,
the ASN path and the saved baseline all went with it, silently. The loader now
distinguishes "missing" from "unreadable", an unreadable file latches the
session into never writing it back, and the status line says so.

The same case is now harder to reach: the config is rewritten on nearly every
keypress, and that write went through `os.WriteFile`, which truncates first. A
crash, a kill or a full disk part-way through left exactly the corrupt file the
bug above then destroyed. Config, `trend.json`, `usage.json` and
`--save-baseline` all write through a temporary file and a rename now.

### SIGHUP could stall the daemon for as long as a DNS timeout

`reloadConfig` reported from `CheckConfig`, which resolves every configured
latency target and loads the whole ASN table — on the update loop, where
nothing else runs. An unresolvable target made a reload cost a resolver
timeout; a 500,000-row ASN table was read twice, once for the check and once
for the reload. Reload now uses `CheckConfigFast`, which leaves out the two
checks that touch the network or a large file, and re-applying an unchanged
`asn_database` path keeps the table that is already loaded. `--check-config` is
unchanged and still does everything.

### The same config file could produce a different keyboard on each start

`newKeymap` resolves two actions bound to the same key first-wins, and walked a
Go map to decide which was first. Actions are walked in name order now.

### Hiding a column shifted every Processes row

Every table renders its rows through its column list except Processes, which
hand-rolled the separators. The header dropped a hidden column and the row did
not, so `hidden_columns` misaligned the whole table from that column rightward,
and click-to-sort then landed on the wrong column.

### A second review pass: functional fixes

- **The IPv6 default route was the kernel's `lo` reject route.** Its metric,
  `0xffffffff`, overflowed a signed parse to 0 and beat the real default, so
  the `gateway6` probe was never created and an IPv6-only host reported
  "default via lo". The metric is parsed unsigned, and `RTF_REJECT` routes are
  skipped in both families.
- **Every bound UDP socket was also listed as a connection** to `0.0.0.0:0`:
  gopsutil renders an unconnected peer as `0.0.0.0`/`::`, never as empty. A
  remote port of 0 now means no peer. Kernel TCP counters are no longer
  attached to a UDP socket that shares a TCP socket's 4-tuple.
- **`esc` on the Interfaces tab quit without saving**, through the list
  widget's own quit binding, and `/` there opened a filter the global keys
  kept stealing from. Both of the widget's bindings are off.
- **Rebinding a key hijacked the overlays.** `"hide-noise": "H"` turned the
  kill prompt's `h` (SIGHUP) into a cancel. Translation now applies to the tabs
  only. A custom key that is also another action's default now always wins
  rather than depending on map order.
- **The daemon wrote its config back over the file on every stop**, reverting
  whatever had been edited since the last `SIGHUP`. A headless session never
  writes the config now, and no longer polls `api.ipify.org` for an address
  nothing displays.
- **A `SIGHUP` reload kept settings deleted from the file** (the baseline,
  hidden columns, bits/s, highlight search).
- **Usage history is flushed every five minutes**, each flush booking only
  what was counted since the last one against the current day. It used to be
  written only on a clean exit, against the exit day: a crash lost all of it,
  and a fortnight's daemon run landed on one date. A connection's first
  interval, and all of a short one, are counted now too.
- **`--check-config` warnings.** A key differing only in case is applied by
  the loader, and an unresolvable latency target may only mean DNS is not up
  yet; both are now warnings that do not fail the check (or the unit's
  `ExecStartPre`).
- **Exit status 2 for every usage or collection error**, as the man page
  says; several paths exited 1, which `--diff` and `--check-baseline` use to
  mean "differences found". Stray positional arguments, negative `--top` /
  `--usage` and `--daemon --from` are refused. `--metrics-listen` is no longer
  bound by one-shot modes that exit immediately.
- **Bash completion of `--view` started the TUI.** `--view=` now lists the
  saved views and exits; both completions use it, and zsh completes the two
  `--diff` files.
- Smaller: pause works in a live `--from ssh://` session; overlays own the
  mouse; going back from a drill restores the cursor; `NaN`/`Inf` thresholds
  are refused; TCP/UDP twins on one address sort stably; the detail overlay no
  longer shows 0% CPU on a process's first poll; a failed event-log rotation
  reopens the log and a daemon reports log I/O errors on stderr; the journal
  echo escapes control characters; CSV exports defuse cells a spreadsheet
  would run as formulas; `NetSampler` is safe against overlapping samples.

## 0.5.1 — 2026-10-12

A documentation audit of the two large rounds that preceded it, plus the two
code fixes it turned up. No new features.

### The help overlay was lying

0.4.0 made the key bindings configurable and gave the overlay a footer saying
"Keys shown are your own bindings". Fifteen of its thirty-six rows still
hardcoded their key, so somebody who rebound `p`, `z`, `b`, `l` or a dozen
others was shown the default and told it was theirs. Every row now reads from
the keymap, and a test rebinds every action to an unmistakable key and asserts
the overlay shows it — which fails against the old code.

### `n` / `N` are rebindable

Match navigation was the only pair of keys the handler understood that the
keymap did not, which quietly made "rebind any action" untrue. They are now
`search-next` and `search-prev`.

### Documentation

- **New `Metrics` section in the README**: all nineteen exported series with
  their types and labels, which were previously named nowhere — awkward for a
  feature whose entire point is being scraped. It marks the nine that only a
  running session can report, and gives the alert rule for
  `ducknetview_last_poll_age_seconds`, the one that reveals a monitor which is
  up but no longer working. The man page gained a shorter `METRICS` section.
- **New event-kind table**: the sixteen `kind` values, with the level each is
  raised at and what raises it. These are what `--log-events` writes, what
  `--on-alert` receives in `DNV_EVENT_KIND` and what labels
  `ducknetview_events_total` — so they are what a hook or an alert rule matches
  on, and none of them were documented.
- **Corrected**: `listener_up` escalates to alert level when the listener is
  **off-baseline**, not when it is exposed off-host. The exposure is carried in
  the event's detail; the escalation is the baseline. The roadmap repeated the
  same mistake from the other direction, claiming nothing fires on baseline
  drift at all — it now describes the real gap, which is narrower: drift that
  was already present when the session started is never reported, because the
  first poll is deliberately the baseline.
- `--from`'s own `--help` line did not mention `ssh://[user@]host`, so the
  flag's most capable mode was invisible to anyone who only ran `--help`.
  `--daemon` now mentions `SIGHUP` there too.
- The project layout had not caught up with `--check-config` or the exporter.
- Two new guards in `docs_test.go`: every exported metric must appear in the
  README's metrics table, and every event kind the `ui` package can record must
  appear in the event-kind table. These are the two interfaces other software
  is written against, and both are easy to extend without remembering a table
  exists.

## 0.5.0 — 2026-10-11

Tier 1 of the 0.4.0 roadmap: the three loose ends that round left.

### The exporter serves what the session already knows

`--metrics-listen` used to re-sample the host on every scrape — correct, but
throwing away everything a running session is already holding. The handler now
asks the update loop for a copy of its state (a `StatsRequest` carrying a reply
channel, because the model is owned by that loop and a mutex over it would have
to be taken by every renderer too) and renders from that. Scrapes went from
roughly a second to sub-millisecond, and the scrape gained what only a running
session can report:

- `ducknetview_last_poll_age_seconds` — **the one metric that can reveal a
  monitor which is up but no longer polling**, which otherwise looks healthy in
  every other series here. `-1` before the first poll, so "never" is
  distinguishable from "just now".
- `ducknetview_polls_total`, `ducknetview_session_uptime_seconds`,
  `ducknetview_paused`, `ducknetview_build_info{version=…}`
- `ducknetview_session_bytes_total{direction=…}` — the session's accounted
  traffic
- `ducknetview_events_total{kind=…}` and `ducknetview_alerts_total`, counted
  rather than derived from the 500-entry ring a long session overflows
- `ducknetview_alert_hook_failures_total`
- `ducknetview_remote_up{host=…}` for a live remote session, absent locally
  rather than exported as a meaningless constant

The host metrics are unchanged, so an existing dashboard keeps working — there
is a test asserting the live scrape is a superset of the sampled one. A session
that cannot answer within two seconds falls back to sampling, which is slower
but always answerable. The TUI's own `--metrics-listen` is served the same way;
binding is now separate from attaching the session, so a taken port still fails
at startup rather than later.

### `--check-config`

The loader is deliberately forgiving — an out-of-range value falls back to its
default, a malformed one is skipped — so that a hand-edited file can never
wedge the interface. The cost of that forgiveness is silence: a watchlist regex
that does not compile, a latency target with no port, a hidden column key that
names nothing, a binding for an action that does not exist, a misspelt key, a
theme that does not exist, an `asn_database` that has moved, a negative
threshold, a malformed baseline entry — all of them simply do nothing, for
ever. `--check-config` reports every one at once, says what was done about it,
and exits `1` (or `2` when the file cannot be parsed at all, which means the
whole file is being ignored rather than one value). Unknown keys are found by
comparing the file against the struct tags, so the check cannot drift from what
the loader understands.

### `SIGHUP` reloads

A daemon that has to restart to pick up a new threshold throws away the session
totals, the event ring, the rate baselines and the trend — most of what makes a
long-running daemon worth running. `SIGHUP` re-reads the config in place and
keeps all of it. The reload is recorded as a `config_reloaded` event, at
warning level when part of the new config had to be ignored, so a reload that
silently halves the rules is not itself silent. A snapshot or remote session
refuses to reload: those are showing another host, and reloading would replace
their forced settings with this machine's.

### Packaging

- The unit gained `ExecReload` (so `systemctl reload ducknetview` works) and an
  `ExecStartPre=/usr/bin/ducknetview --check-config`, so it refuses to start
  rather than running with half its rules disabled.

### Fixed

- The flag-documentation guard added in 0.3.1 matched on substrings, so
  `--metrics` counted as documented wherever `--metrics-listen` appeared. It
  now matches whole flag names. (Both were genuinely documented; the weakness
  was in the check.)

## 0.4.0 — 2026-10-11

The whole 0.3.1 roadmap, tiers 1 to 3. Fourteen features; the theme running
through the first four is that everything this tool measures was only usable
while somebody was looking at it.

### Headless and scriptable

- **`--daemon`** runs the model with no renderer and no input attached: the
  same polling, rates, event detection and alert rules, writing events to
  stdout and stopping cleanly on `SIGINT`/`SIGTERM` (which is what persists the
  day's usage totals). `--log-events` and `--on-alert` previously only did
  anything while the TUI was open, which is backwards — the moment you stop
  watching is the moment you want to be told.
- **`--metrics-listen ADDR`** serves the Prometheus metrics over HTTP at
  `/metrics`, so a scraper can reach them directly instead of reading a
  cron-written textfile. A scrape costs a second of sampling and is cached for
  five, so concurrent scrapers share one measurement. Runs alongside the TUI or
  the daemon.
- **`--diff old.json new.json`** reports what changed between two snapshots:
  listeners gained and lost, processes that appeared, remote hosts contacted
  for the first time, links that went away. Exits `1` on any difference, like
  `diff(1)`. Processes are compared by name so a restart is not a change, and
  listeners by bind address so a service moving from `127.0.0.1` to `0.0.0.0`
  reads as exactly that.
- **`--from ssh://host`** is the live version of the snapshot viewer: the same
  `ssh HOST ducknetview --json` re-run on the refresh interval. Two consecutive
  fetches carry the same cumulative counters a local poll would, so throughput,
  session totals, the event log and every alert rule work on the remote host
  with nothing installed there but the binary. A failed fetch keeps the last
  view and marks the header stale rather than ending the session.

### In the interface

- **`F` follows a process or a listener into its connections** and back again.
  Seeing a process move 40 MB/s and then retyping its name into the Connections
  search was the gap `a` and `w` closed for the baseline and the watchlist. A
  folded row follows every PID it stands for.
- **Settings overlay (`,`)** — the six alert thresholds, the latency targets,
  the hidden columns and the theme had no key binding at all. The overlay edits
  them in place and writes the config as it goes; invalid input says why rather
  than being dropped.
- **`T` arranges the Processes tab as a tree** of what started what, which `A`
  (fold by name) structurally cannot answer. A process whose parent holds no
  sockets is a root rather than a hidden row, and a parentage cycle is broken
  rather than followed.
- **Themes** — `default`, `contrast` (for a light terminal or a projector,
  where the greys carrying most of the dimming are illegible) and `mono`.
  `NO_COLOR` still overrides all of them.
- **Remappable keys** — `"keys": {"closed": "Z"}` rebinds any of the ~36
  actions. An unknown action, a reserved key or one another action already owns
  is ignored rather than obeyed, so a bad config cannot leave the tool
  unusable; rebinding takes the default key away so one press never does two
  things; and the help overlay renders what is actually bound.

### New data

- **IPv6 neighbours**, which the Routes tab previously had to explain it could
  not show. `/proc/net/arp` has never carried them, so the neighbour table is
  now an `rtnetlink` `RTM_GETNEIGH` dump covering both families, with the
  kernel's own cache state (reachable / stale / incomplete / …) — reusing the
  netlink plumbing the socket counters already needed rather than adding a
  dependency. Falls back to `/proc/net/arp` where netlink is unavailable.
- **Network ownership** — point `asn_database` at an ip2asn TSV (plain or
  gzipped) and an OWNER column appears on the Connections tab, sortable, with
  the AS number and country in the detail overlay. Nothing bundled, no
  dependency, no lookup leaving the host.
- **A 24-hour trend on the Overview** — per-minute throughput peaks kept in
  `trend.json`, the only chart in the tool that survives a restart. Peaks
  rather than means, because a ten-second burst averaged over a minute looks
  like nothing; gaps render as gaps rather than compressing the time axis.
- **Interface alert rule** (`alert_iface_drops_per_min`) — errors and drops
  were collected and displayed from the start but could not fire anything,
  which made the link the one measured thing the tool could not tell you about.
  Measured as a rate, since the counters are cumulative since boot.
- **Snapshots now carry the host's configuration** — routes, neighbours,
  resolvers, Wi-Fi state and one gateway latency probe — so `--from` describes
  the remote machine's Routes tab instead of apologising for it. `--json` now
  marshals the viewer's own type, so what `--from` can read is by construction
  what `--json` writes. The gateway probe runs during the second the sampler
  already spends waiting, so it costs no extra time.

### Packaging

- The `.deb` now ships a systemd unit for `--daemon`, disabled by default:
  `DynamicUser`, no privileges, state in `/var/lib/ducknetview`, events in
  `/var/log/ducknetview/`, metrics on `127.0.0.1:9847`.
- **`build-deb.sh` was compiling `cmd/ducknetview/main.go` rather than the
  package**, which produced no binary at all the moment `main` grew a second
  file — and `mv` failing was the only sign. The .deb would have shipped with
  the man page and completions and no `ducknetview` in it.

### Internal

- The two large message handlers were extracted into `applyNetSnapshot` and
  `applyConnInfo`, which is what lets a live remote session reuse the entire
  local pipeline rather than reimplementing it. The snapshot guards added in
  the 0.3.0 review stay in the message handlers, where they belong.
- `probe.LatencySample` round-trips through JSON: it holds an `error`, which
  cannot be unmarshalled back, so a snapshot carrying a failed probe would have
  failed to load at all.
- New smoke test presses every binding on every tab at four terminal sizes and
  renders the result, plus a check that nothing overflows 80 columns with the
  tree, a drill and the owner column all on at once.

## 0.3.1 — 2026-10-10

Documentation and packaging only; no behaviour change.

- **New `Configuration` section in the README** listing every key in
  `config.json`: what sets it, what it means, and which ones have no key binding
  and are meant to be hand-edited. `hidden_columns` and `rates_in_bits` were
  previously undocumented, and the valid column keys were only discoverable by
  reading the source.
- **New `CONFIGURATION` section in the man page**, covering the same ground for
  readers who never open the README.
- Fixed a README contradiction: the Notes section claimed quick filters were
  "session-only and not persisted" while the Features section (correctly) said
  they were. They are persisted.
- Fixed the documented sort cycles: the Connections tab also cycles through
  `rtt` and `retrans`, and the grouped view through `bytes`.
- The watchlist note still said it could only be edited by hand; `w` has added
  and removed remotes since 0.3.0.
- Moved the "first poll establishes a baseline rather than reporting everything
  as new" sentence off the reverse-DNS bullet, where it had been spliced, and
  onto the event log it describes.
- Refreshed the project layout, which had not mentioned routes, latency probes,
  Wi-Fi state, metrics, usage history or the snapshot viewer.
- `--usage-all` and `--help` are now documented in the man page, and the zsh
  completion offers `--help` and the `procs` / `conns` / `neighbours` tab
  aliases that bash completion already knew about.
- `DEBIAN/control` gained `Section`, `Priority`, `Homepage` and a real extended
  description, and its `Installed-Size` is now computed from the staged tree by
  `build-deb.sh`. The hardcoded value had drifted to less than half the truth
  (7300 KiB recorded, 15192 KiB actual).
- New `cmd/ducknetview/docs_test.go`: every flag `main.go` defines must appear
  in the man page and both completions, and the version must agree across
  `version.go`, the README and the man page header. This is the drift that this
  release was mostly spent fixing.

## 0.3.0 — 2026-08-20

Seven tabs, scriptable surfaces, and the interaction loops the previous release
left half-open.

- **Routes tab** — the default route in use, the configured nameservers, the
  full IPv4/IPv6 routing tables and the neighbour (ARP) table with a
  best-effort MAC vendor.
- **Latency probes** — TCP-handshake round trip to the default gateway, with a
  short history on the Overview. Extra targets via `latency_targets`; a refused
  connection counts as a valid timing.
- **Wi-Fi radio state** on the Interfaces tab: signal in dBm with a rating,
  link quality and the noise floor where the driver reports one.
- **`--from`** browses a `--json` snapshot instead of the live host, so
  `ssh host ducknetview --json | ducknetview --from -` inspects a remote machine
  with nothing installed there. **`--metrics`** emits Prometheus text for a
  node_exporter textfile directory, **`--top`** prints the busiest processes and
  hosts, and **`--usage` / `--usage-all`** print recorded daily traffic.
- **Daily usage history** — session totals merged into `usage.json` on exit,
  40 days deep, the 50 biggest processes and hosts per day.
- **New alert rules**, all opt-in: RTT threshold, retransmits per minute,
  connection-count growth (a leak) and per-process fan-out (a scan).
- **`listener_moved`** correlates a listener vanishing and reappearing into one
  event, raised to alert level when the move widens its exposure
  (`127.0.0.1:5432` → `0.0.0.0:5432`).
- **Closed interaction loops**: `a` accepts one listener into the baseline
  instead of all-or-nothing, and `w` adds or removes a watchlist remote without
  editing JSON.
- **Process aggregation** (`A`) folds rows sharing a name into one; **bits/s**
  (`U`); **IFACE column and `i` filter**; **`d`** acknowledges alerts; a quit
  confirmation; `NO_COLOR`; configurable `hidden_columns`.
- Packaging: man page and bash/zsh completions shipped by `make install` and
  `build-deb.sh`; CI runs fmt, vet, race tests and staticcheck, cross-compiles
  for macOS, Windows and FreeBSD, and builds both .debs.

### Fixed

- **`--from` was silently overwritten by the local host**: `Init()` issued the
  live collectors unconditionally and no handler checked `snapshotOnly`, so a
  remote snapshot was replaced by this machine's data within a second. Only
  reproducible by snapshotting a *different* host.
- Snapshot mode persisted its forced settings into the user's config on quit.
- Ephemeral UDP client sockets inflated the exposed-listener count on the
  Overview, in the Prometheus gauge and in the Ports "N new" badge; all three
  now agree on `probe.IsServiceListener`.
- `alertFired` was only pruned on the throughput path, so a config with only
  quality rules grew it forever.
- The `i` interface filter was never applied to the closed-connections view
  although `anyFilterActive()` claimed it was.
- Latency targets without a port were probed forever, showing "no response".
- `--check-baseline`'s clean message counted sockets it never compares, and
  `--usage` advertised a "(0 for all)" that did nothing.

## 0.2.0 — 2026-08-11

- **Session totals** per process, host and session, with a Top-talkers panel;
  `t` swaps the throughput columns between current rate and total.
- **Closed-connection history** (`z`): the last 200 connections with their final
  counters and lifetime.
- **Alerts** on per-process and per-connection throughput, with `--on-alert` to
  run a command (argv + env, never a shell) and portable baselines via
  `--save-baseline` / `--baseline`.
- **RTT and RTX columns** from the netlink `tcp_info` dump, plus send/receive
  queue depth in the detail overlay.
- **Column specs** — every table declares its columns once, so the header, the
  sort arrow and mouse hit-testing cannot drift apart.
- **Search** gained `re:` regular expressions, a filter/highlight toggle (`\`)
  and `n` / `N` match jumping.
- Fixed `Collect`'s truncation ranking by connection count alone, which could
  drop a single-socket 500 MB/s transfer before the Processes tab saw it.

## 0.1.0 — 2026-08-08

- **Per-connection and per-process throughput** read from the kernel's own
  socket counters over netlink `sock_diag` — the same source as `ss -ti`, with
  no elevated privileges. Linux and TCP only; the columns hide themselves
  elsewhere.
- **Events tab** — a 500-entry log of listeners appearing and disappearing,
  watchlist hits, first contact with a new public host, and interface changes.
  `--log-events` writes JSONL.
- **Listener baseline** (`b` / `B`), feeding the Overview and `--check-baseline`
  for cron. UDP sockets on ephemeral ports are excluded, or the baseline is
  permanently dirty.
- CPU% sampled between polls, container ids from cgroups, USER columns, iface
  errors/drops/pps, and the version single-sourced in `internal/version`.

## 0.0.5 — 2026-07-19

- Connections tab, row-detail overlay (`enter`), process signalling (`x`),
  service names, IP scope colouring, quick filters, watchlist, CSV export
  (`e`), `--once` / `--json`, a security summary on the Overview, and config
  persistence.
- Fixed search boxes that could not receive `q`, arrows, `tab`, `/` or `ctrl+e`;
  a two-character clip on every table's rightmost column; sparkline overflow on
  wide terminals; the cursor being left off-screen after a sort or filter; and a
  counter reset wrapping an interface's byte delta into a huge spike.

## 0.0.4 — 2025-12-15

- Overview, Interfaces, Ports and Processes tabs; search; external IP; arm64
  package builds.

---

Releases before 0.3.0 were not tagged, and 0.0.6, 0.0.7 and 0.1.0 existed only
in the working tree — their contents are listed under the release that first
carried them into a commit.
