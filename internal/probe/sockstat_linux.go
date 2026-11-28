//go:build linux

package probe

import (
	"encoding/binary"
	"fmt"
	"net"
	"syscall"
	"time"
)

// Per-socket byte counters come from the kernel's sock_diag netlink interface
// (the same source `ss -ti` reads). Unlike /proc/net/tcp it reports each
// socket's tcp_info, which carries cumulative acked/received byte counts — the
// only way to get per-connection throughput without packet capture or eBPF.
const (
	netlinkInetDiag  = 4  // NETLINK_INET_DIAG
	sockDiagByFamily = 20 // SOCK_DIAG_BY_FAMILY request type
	inetDiagInfo     = 2  // INET_DIAG_INFO attribute type

	sizeofDiagReqV2 = 56
	sizeofDiagMsg   = 72

	// Byte offsets into struct tcp_info (linux/uapi/linux/tcp.h). Everything up
	// to tcpi_bytes_received has been stable since Linux 4.1; newer fields are
	// appended, so a length check is enough to stay forward compatible.
	tcpInfoRTT           = 68  // tcpi_rtt, microseconds
	tcpInfoTotalRetrans  = 100 // tcpi_total_retrans
	tcpInfoBytesAcked    = 120 // tcpi_bytes_acked
	tcpInfoBytesReceived = 128 // tcpi_bytes_received
	tcpInfoMinRTT        = 148 // tcpi_min_rtt, microseconds (Linux 4.6+)
	tcpInfoMinLen        = tcpInfoBytesReceived + 8
	tcpInfoMinRTTLen     = tcpInfoMinRTT + 4

	// Offsets into inet_diag_msg itself, after the 48-byte sockid at offset 4.
	diagMsgRecvQ = 56
	diagMsgSendQ = 60

	tcpStateListen = 10 // TCP_LISTEN in inet_diag_msg.idiag_state

	diagRecvTimeout = 2 * time.Second
	// Backstop against a runaway multipart dump. The kernel batches roughly
	// 90 sockets per read, so the previous cap of 512 silently dropped the
	// counters of every socket past ~47k per family on a busy proxy or load
	// balancer. Each read is still bounded by diagRecvTimeout.
	diagMaxReads = 1 << 16

	// tcpStateTimeWait is TCP_TIME_WAIT. TIME_WAIT sockets carry no tcp_info,
	// so parseDiagMessage discards them anyway; asking the kernel not to send
	// them keeps a host with tens of thousands of them from eating the read
	// budget.
	tcpStateTimeWait = 6

	// diagStates is the idiag_states mask: every TCP state but TIME_WAIT.
	diagStates = ^uint32(0) &^ (1 << tcpStateTimeWait)
)

// SockStats returns per-connection kernel counters keyed by SockKey. TCP only:
// UDP sockets have no equivalent accounting. Sockets are reported for every
// user (the same visibility `ss` has), but a failure is never fatal — callers
// treat an empty map as "throughput unavailable".
func SockStats() (map[string]SockStat, error) {
	out := make(map[string]SockStat, 128)

	var firstErr error
	for _, family := range []uint8{syscall.AF_INET, syscall.AF_INET6} {
		if err := dumpTCPDiag(family, out); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func dumpTCPDiag(family uint8, out map[string]SockStat) error {
	fd, err := openDiagSocket()
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	return dumpTCPDiagOn(fd, family, out)
}

// openDiagSocket opens a sock_diag netlink socket. The socket answers for the
// network namespace it was created in, whichever thread later reads it — which
// is what lets nsSockStats leave a foreign namespace before dumping.
func openDiagSocket() (int, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM, netlinkInetDiag)
	if err != nil {
		return -1, err
	}

	// Without a receive timeout a lost or dropped multipart dump would block the
	// refresh command goroutine forever.
	tv := syscall.NsecToTimeval(int64(diagRecvTimeout))
	if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv); err != nil {
		syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}

// dumpTCPDiagOn runs one family's TCP dump on an open sock_diag socket.
//
// Each family's request carries its own sequence number and only replies
// bearing it are consumed. A dump that ended early (a timeout, or the read
// cap) leaves the rest of its reply queued on the socket; without the check the
// next family's loop would read those stale messages, stop at their
// NLMSG_DONE and silently report nothing of its own.
func dumpTCPDiagOn(fd int, family uint8, out map[string]SockStat) error {
	seq := diagSeq(family)
	if err := syscall.Sendto(fd, diagRequest(family), 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}

	buf := make([]byte, 1<<20)
	for reads := 0; reads < diagMaxReads; reads++ {
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err == syscall.EINTR {
			// With SO_RCVTIMEO set, recvfrom is not restarted after a signal
			// (SIGWINCH on every terminal resize, for one).
			continue
		}
		if err != nil {
			return err
		}
		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return err
		}
		for _, msg := range msgs {
			if msg.Header.Seq != seq {
				continue // left over from an earlier, abandoned dump
			}
			switch msg.Header.Type {
			case syscall.NLMSG_DONE:
				return nil
			case syscall.NLMSG_ERROR:
				if len(msg.Data) >= 4 {
					if errno := int32(binary.NativeEndian.Uint32(msg.Data[0:4])); errno != 0 {
						return fmt.Errorf("inet_diag: %w", syscall.Errno(-errno))
					}
				}
				return nil
			}
			if key, st, ok := parseDiagMessage(msg.Data); ok {
				// Listeners on one address (SO_REUSEPORT) share a key: keep
				// counting them rather than letting the last one stand alone.
				if prev, seen := out[key]; seen && st.Sockets > 0 {
					st.Sockets += prev.Sockets
				}
				out[key] = st
			}
		}
	}
	return nil
}

// diagRequest builds an INET_DIAG_REQ_V2 dump request for all TCP sockets of
// the given address family, asking for the INET_DIAG_INFO (tcp_info) extension.
func diagRequest(family uint8) []byte {
	req := make([]byte, syscall.SizeofNlMsghdr+sizeofDiagReqV2)

	binary.NativeEndian.PutUint32(req[0:4], uint32(len(req)))
	binary.NativeEndian.PutUint16(req[4:6], sockDiagByFamily)
	binary.NativeEndian.PutUint16(req[6:8], syscall.NLM_F_REQUEST|syscall.NLM_F_DUMP)
	binary.NativeEndian.PutUint32(req[8:12], diagSeq(family))

	body := req[syscall.SizeofNlMsghdr:]
	body[0] = family
	body[1] = syscall.IPPROTO_TCP
	body[2] = 1 << (inetDiagInfo - 1) // ext bitmask
	binary.NativeEndian.PutUint32(body[4:8], diagStates)

	return req
}

// diagSeq is the netlink sequence number of a family's dump request, distinct
// per family so a reader can tell its own replies from a previous dump's.
func diagSeq(family uint8) uint32 { return 0x646e0000 | uint32(family) }

// parseDiagMessage decodes one inet_diag_msg and its attributes. ok is false
// for messages that are too short or carry no tcp_info (e.g. TIME_WAIT sockets,
// which the kernel reports without the extension).
//
// Listening sockets are keyed by ListenKey instead, and need no tcp_info: for
// them the kernel reuses the queue fields of inet_diag_msg itself, reporting
// the current accept-queue depth as RecvQ and the listen() backlog as SendQ.
func parseDiagMessage(data []byte) (string, SockStat, bool) {
	if len(data) < sizeofDiagMsg {
		return "", SockStat{}, false
	}

	// inet_diag_msg: family, state, timer, retrans, then inet_diag_sockid at
	// offset 4 (sport, dport big-endian; 16-byte src and dst).
	family := data[0]
	local := diagEndpoint(family, data[8:24], binary.BigEndian.Uint16(data[4:6]))
	remote := diagEndpoint(family, data[24:40], binary.BigEndian.Uint16(data[6:8]))
	if local == "" || remote == "" {
		return "", SockStat{}, false
	}
	recvQ := binary.NativeEndian.Uint32(data[diagMsgRecvQ : diagMsgRecvQ+4])
	sendQ := binary.NativeEndian.Uint32(data[diagMsgSendQ : diagMsgSendQ+4])

	if data[1] == tcpStateListen {
		return ListenKey(local), SockStat{RecvQ: recvQ, SendQ: sendQ, Sockets: 1}, true
	}

	st, ok := parseDiagInfo(data[sizeofDiagMsg:])
	if !ok {
		return "", SockStat{}, false
	}
	st.RecvQ, st.SendQ = recvQ, sendQ

	return SockKey(local, remote), st, true
}

// parseDiagInfo walks the netlink attributes following an inet_diag_msg and
// extracts the counters from INET_DIAG_INFO.
func parseDiagInfo(attrs []byte) (SockStat, bool) {
	for len(attrs) >= 4 {
		length := int(binary.NativeEndian.Uint16(attrs[0:2]))
		typ := binary.NativeEndian.Uint16(attrs[2:4])
		if length < 4 || length > len(attrs) {
			return SockStat{}, false
		}

		if typ == inetDiagInfo {
			payload := attrs[4:length]
			if len(payload) < tcpInfoMinLen {
				return SockStat{}, false
			}
			st := SockStat{
				TxBytes: binary.NativeEndian.Uint64(payload[tcpInfoBytesAcked : tcpInfoBytesAcked+8]),
				RxBytes: binary.NativeEndian.Uint64(payload[tcpInfoBytesReceived : tcpInfoBytesReceived+8]),
				RTT:     time.Duration(binary.NativeEndian.Uint32(payload[tcpInfoRTT:tcpInfoRTT+4])) * time.Microsecond,
				Retrans: binary.NativeEndian.Uint32(payload[tcpInfoTotalRetrans : tcpInfoTotalRetrans+4]),
			}
			// tcpi_min_rtt only exists on Linux 4.6+; older kernels simply send
			// a shorter tcp_info.
			if len(payload) >= tcpInfoMinRTTLen {
				st.MinRTT = time.Duration(binary.NativeEndian.Uint32(payload[tcpInfoMinRTT:tcpInfoMinRTT+4])) * time.Microsecond
			}
			return st, true
		}

		aligned := (length + 3) &^ 3
		if aligned > len(attrs) {
			break
		}
		attrs = attrs[aligned:]
	}
	return SockStat{}, false
}

// diagEndpoint renders a netlink sockid address as the unbracketed "ip:port"
// form the rest of the package uses.
func diagEndpoint(family uint8, raw []byte, port uint16) string {
	var ip net.IP
	switch family {
	case syscall.AF_INET:
		if len(raw) < 4 {
			return ""
		}
		ip = net.IP(raw[:4])
	case syscall.AF_INET6:
		if len(raw) < 16 {
			return ""
		}
		ip = net.IP(raw[:16])
	default:
		return ""
	}
	return JoinHostPort(ip.String(), int(port))
}
