//go:build linux

package probe

import (
	"encoding/binary"
	"syscall"
	"testing"
	"time"
)

// diagMessage builds a synthetic inet_diag_msg for an IPv4 socket, optionally
// followed by an INET_DIAG_INFO attribute holding a tcp_info of infoLen bytes.
func diagMessage(src, dst [4]byte, sport, dport uint16, infoLen int, acked, received uint64, rttUs uint32) []byte {
	msg := make([]byte, sizeofDiagMsg)
	msg[0] = 2 // AF_INET
	msg[1] = 1 // TCP_ESTABLISHED
	binary.BigEndian.PutUint16(msg[4:6], sport)
	binary.BigEndian.PutUint16(msg[6:8], dport)
	copy(msg[8:12], src[:])
	copy(msg[24:28], dst[:])

	if infoLen == 0 {
		return msg
	}

	attr := make([]byte, 4+infoLen)
	binary.NativeEndian.PutUint16(attr[0:2], uint16(len(attr)))
	binary.NativeEndian.PutUint16(attr[2:4], inetDiagInfo)
	info := attr[4:]
	if infoLen >= tcpInfoMinLen {
		binary.NativeEndian.PutUint32(info[tcpInfoRTT:tcpInfoRTT+4], rttUs)
		binary.NativeEndian.PutUint64(info[tcpInfoBytesAcked:tcpInfoBytesAcked+8], acked)
		binary.NativeEndian.PutUint64(info[tcpInfoBytesReceived:tcpInfoBytesReceived+8], received)
	}
	return append(msg, attr...)
}

func TestParseDiagMessage(t *testing.T) {
	data := diagMessage([4]byte{10, 0, 0, 5}, [4]byte{8, 8, 8, 8}, 51000, 443, tcpInfoMinLen, 4096, 8192, 12500)

	key, st, ok := parseDiagMessage(data)
	if !ok {
		t.Fatal("parseDiagMessage returned ok=false for a well-formed message")
	}
	if want := "10.0.0.5:51000|8.8.8.8:443"; key != want {
		t.Errorf("key = %q, want %q", key, want)
	}
	if st.TxBytes != 4096 || st.RxBytes != 8192 {
		t.Errorf("counters = (tx %d, rx %d), want (4096, 8192)", st.TxBytes, st.RxBytes)
	}
	if st.RTT != 12500*time.Microsecond {
		t.Errorf("RTT = %s, want 12.5ms", st.RTT)
	}
}

// TIME_WAIT sockets and older kernels come back without the extension or with a
// shorter tcp_info; neither may be read past its length.
func TestParseDiagMessageRejectsIncomplete(t *testing.T) {
	full := [4]byte{10, 0, 0, 5}
	cases := map[string][]byte{
		"truncated msg":  make([]byte, sizeofDiagMsg-1),
		"no attributes":  diagMessage(full, full, 1, 2, 0, 0, 0, 0),
		"short tcp_info": diagMessage(full, full, 1, 2, tcpInfoMinLen-8, 1, 2, 3),
	}
	for name, data := range cases {
		if _, _, ok := parseDiagMessage(data); ok {
			t.Errorf("%s: expected ok=false", name)
		}
	}
}

// Attributes ahead of INET_DIAG_INFO must be skipped with correct 4-byte
// alignment, or the walk desynchronises and reads garbage.
func TestParseDiagInfoSkipsPrecedingAttrs(t *testing.T) {
	other := make([]byte, 4+6) // 10 bytes: pads to 12
	binary.NativeEndian.PutUint16(other[0:2], 10)
	binary.NativeEndian.PutUint16(other[2:4], 1) // INET_DIAG_MEMINFO

	info := make([]byte, 4+tcpInfoMinLen)
	binary.NativeEndian.PutUint16(info[0:2], uint16(len(info)))
	binary.NativeEndian.PutUint16(info[2:4], inetDiagInfo)
	binary.NativeEndian.PutUint64(info[4+tcpInfoBytesAcked:4+tcpInfoBytesAcked+8], 777)

	attrs := append(other, make([]byte, 2)...) // alignment padding
	attrs = append(attrs, info...)

	st, ok := parseDiagInfo(attrs)
	if !ok || st.TxBytes != 777 {
		t.Fatalf("parseDiagInfo = (%+v, %v), want TxBytes 777", st, ok)
	}
}

// A real dump must not error out on the machine running the tests, and must at
// least agree with itself about key formatting.
func TestSockStatsSmoke(t *testing.T) {
	stats, err := SockStats()
	if err != nil {
		t.Skipf("sock_diag unavailable: %v", err)
	}
	for key, st := range stats {
		if key == "" {
			t.Error("empty key in SockStats result")
		}
		if st.RTT < 0 {
			t.Errorf("%s: negative RTT %s", key, st.RTT)
		}
	}
}

// The quality fields live at higher tcp_info offsets than the byte counters,
// and the queues come from inet_diag_msg itself rather than the attribute.
func TestParseDiagMessageQualityFields(t *testing.T) {
	data := diagMessage([4]byte{10, 0, 0, 5}, [4]byte{8, 8, 8, 8}, 51000, 443, tcpInfoMinRTTLen, 4096, 8192, 12500)
	binary.NativeEndian.PutUint32(data[diagMsgRecvQ:diagMsgRecvQ+4], 128)
	binary.NativeEndian.PutUint32(data[diagMsgSendQ:diagMsgSendQ+4], 4096)

	info := data[sizeofDiagMsg+4:]
	binary.NativeEndian.PutUint32(info[tcpInfoTotalRetrans:tcpInfoTotalRetrans+4], 7)
	binary.NativeEndian.PutUint32(info[tcpInfoMinRTT:tcpInfoMinRTT+4], 2500)

	_, st, ok := parseDiagMessage(data)
	if !ok {
		t.Fatal("parseDiagMessage returned ok=false")
	}
	if st.Retrans != 7 {
		t.Errorf("Retrans = %d, want 7", st.Retrans)
	}
	if st.MinRTT != 2500*time.Microsecond {
		t.Errorf("MinRTT = %s, want 2.5ms", st.MinRTT)
	}
	if st.RecvQ != 128 || st.SendQ != 4096 {
		t.Errorf("queues = (rq %d, wq %d), want (128, 4096)", st.RecvQ, st.SendQ)
	}

}

// A pre-4.6 kernel sends a tcp_info without tcpi_min_rtt; the shorter payload
// must still yield the byte counters rather than being rejected or misread.
func TestParseDiagMessageOldKernelTcpInfo(t *testing.T) {
	data := diagMessage([4]byte{10, 0, 0, 5}, [4]byte{8, 8, 8, 8}, 1, 2, tcpInfoMinLen, 111, 222, 333)

	_, st, ok := parseDiagMessage(data)
	if !ok {
		t.Fatal("a short-but-valid tcp_info should still parse")
	}
	if st.TxBytes != 111 || st.RxBytes != 222 {
		t.Errorf("counters = (%d, %d), want (111, 222)", st.TxBytes, st.RxBytes)
	}
	if st.MinRTT != 0 {
		t.Errorf("MinRTT = %s, want zero when the kernel did not report it", st.MinRTT)
	}
}

// A listener is reported with its accept-queue depth in RecvQ and the backlog
// in SendQ, and must be returned even without tcp_info.
func TestParseDiagMessageListener(t *testing.T) {
	data := diagMessage([4]byte{0, 0, 0, 0}, [4]byte{0, 0, 0, 0}, 8080, 0, 0, 0, 0, 0)
	data[1] = tcpStateListen
	binary.NativeEndian.PutUint32(data[diagMsgRecvQ:], 12)
	binary.NativeEndian.PutUint32(data[diagMsgSendQ:], 128)

	key, st, ok := parseDiagMessage(data)
	if !ok {
		t.Fatal("ok = false for a listener without tcp_info")
	}
	if want := ListenKey("0.0.0.0:8080"); key != want {
		t.Errorf("key = %q, want %q", key, want)
	}
	if st.RecvQ != 12 || st.SendQ != 128 {
		t.Errorf("queue = %d/%d, want 12/128", st.RecvQ, st.SendQ)
	}
	if st.Sockets != 1 {
		t.Errorf("a lone listener reports %d sockets, want 1", st.Sockets)
	}
}

// Listeners sharing one address (SO_REUSEPORT) share one key, so the dump has
// to count them: the last one standing alone would hide that a second process
// is accepting on the same port.
func TestDumpCountsListenersOnOneAddress(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET, 0)
	if err != nil {
		t.Skipf("socketpair: %v", err)
	}
	defer syscall.Close(fds[0])
	defer syscall.Close(fds[1])

	nlmsg := func(typ uint16, seq uint32, body []byte) []byte {
		b := make([]byte, syscall.SizeofNlMsghdr+len(body))
		binary.NativeEndian.PutUint32(b[0:4], uint32(len(b)))
		binary.NativeEndian.PutUint16(b[4:6], typ)
		binary.NativeEndian.PutUint32(b[8:12], seq)
		copy(b[syscall.SizeofNlMsghdr:], body)
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	seq := diagSeq(syscall.AF_INET)
	listener := func(port uint16) []byte {
		d := diagMessage([4]byte{}, [4]byte{}, port, 0, 0, 0, 0, 0)
		d[1] = tcpStateListen
		return nlmsg(sockDiagByFamily, seq, d)
	}
	var reply []byte
	for _, p := range []uint16{8080, 8080, 8080, 9090} {
		reply = append(reply, listener(p)...)
	}
	reply = append(reply, nlmsg(syscall.NLMSG_DONE, seq, make([]byte, 4))...)
	if _, err := syscall.Write(fds[1], reply); err != nil {
		t.Fatal(err)
	}

	out := map[string]SockStat{}
	if err := dumpTCPDiagOn(fds[0], syscall.AF_INET, out); err != nil {
		t.Fatalf("dump: %v", err)
	}
	if got := out[ListenKey("0.0.0.0:8080")].Sockets; got != 3 {
		t.Errorf("three sockets on 0.0.0.0:8080 counted as %d", got)
	}
	if got := out[ListenKey("0.0.0.0:9090")].Sockets; got != 1 {
		t.Errorf("one socket on 0.0.0.0:9090 counted as %d", got)
	}
}

// Each family's dump must carry its own sequence number and must not ask for
// TIME_WAIT sockets, which have no tcp_info and only burn the read budget on a
// busy host.
func TestDiagRequestSeqAndStates(t *testing.T) {
	v4, v6 := diagRequest(syscall.AF_INET), diagRequest(syscall.AF_INET6)
	s4 := binary.NativeEndian.Uint32(v4[8:12])
	s6 := binary.NativeEndian.Uint32(v6[8:12])
	if s4 == s6 {
		t.Fatalf("both families use sequence %d; a stale v4 tail would be read as the v6 reply", s4)
	}
	if s4 != diagSeq(syscall.AF_INET) || s6 != diagSeq(syscall.AF_INET6) {
		t.Errorf("sequence numbers %d/%d do not match diagSeq", s4, s6)
	}
	states := binary.NativeEndian.Uint32(v4[syscall.SizeofNlMsghdr+4:])
	if states&(1<<tcpStateTimeWait) != 0 {
		t.Error("dump asks for TIME_WAIT sockets")
	}
	for _, st := range []uint{1 /*ESTABLISHED*/, tcpStateListen, 8 /*CLOSE_WAIT*/} {
		if states&(1<<st) == 0 {
			t.Errorf("dump does not ask for state %d", st)
		}
	}
}

// A reply left queued by an abandoned dump (another sequence number) must be
// skipped rather than ending this dump at its NLMSG_DONE. Driven over a real
// socketpair so dumpTCPDiagOn's read loop runs unmodified.
func TestDumpIgnoresStaleReplies(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET, 0)
	if err != nil {
		t.Skipf("socketpair: %v", err)
	}
	defer syscall.Close(fds[0])
	defer syscall.Close(fds[1])

	nlmsg := func(typ uint16, seq uint32, body []byte) []byte {
		b := make([]byte, syscall.SizeofNlMsghdr+len(body))
		binary.NativeEndian.PutUint32(b[0:4], uint32(len(b)))
		binary.NativeEndian.PutUint16(b[4:6], typ)
		binary.NativeEndian.PutUint32(b[8:12], seq)
		copy(b[syscall.SizeofNlMsghdr:], body)
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	seq := diagSeq(syscall.AF_INET6)
	stale := nlmsg(syscall.NLMSG_DONE, diagSeq(syscall.AF_INET), make([]byte, 4))
	body := diagMessage([4]byte{10, 0, 0, 5}, [4]byte{8, 8, 8, 8}, 1234, 443, tcpInfoMinLen, 10, 20, 0)
	fresh := append(nlmsg(sockDiagByFamily, seq, body), nlmsg(syscall.NLMSG_DONE, seq, make([]byte, 4))...)
	// The fake "kernel" side: the request is read and discarded, then the
	// stale tail and this dump's reply arrive.
	for _, m := range [][]byte{stale, fresh} {
		if _, err := syscall.Write(fds[1], m); err != nil {
			t.Fatal(err)
		}
	}

	out := map[string]SockStat{}
	// Sendto on a connected socketpair ignores the netlink address.
	if err := dumpTCPDiagOn(fds[0], syscall.AF_INET6, out); err != nil {
		t.Fatalf("dump: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("got %d sockets, want the 1 in this dump's reply (stale DONE ended it early?)", len(out))
	}
}
