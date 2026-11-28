//go:build e2e

package e2e

import (
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/nexusriot/ducknetview/internal/probe"
)

// On a real kernel, IPv6 endpoints come out bracketed in --json, the accepted
// ends read as inbound, and the exporter names the listener's busiest source.
func TestIPv6EndpointsAndListenerSources(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback here: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	const clients = 3
	for i := 0; i < clients; i++ {
		c, err := net.Dial("tcp6", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		s, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
	}

	cfg := configDir(t)
	snap := snapshot(t, cfg)

	want := fmt.Sprintf("[::1]:%d", port)
	found := false
	for _, p := range snap.Ports {
		if p.Proto == "tcp" && p.Local == want {
			found = true
			if p.Clients != clients {
				t.Errorf("%s has %d clients, want %d", want, p.Clients, clients)
			}
		}
		if strings.HasPrefix(p.Local, ":::") || strings.HasPrefix(p.Local, "::1:") {
			t.Errorf("unbracketed listener %q", p.Local)
		}
	}
	if !found {
		t.Fatalf("listener %s missing from the snapshot", want)
	}

	in := 0
	for _, c := range snap.Connections {
		if c.Local == want {
			in++
			if c.Direction != probe.DirIn || !strings.HasPrefix(c.Remote, "[::1]:") {
				t.Errorf("accepted end %s ← %s reads as %q", c.Local, c.Remote, c.Direction)
			}
		}
	}
	if in != clients {
		t.Errorf("%d accepted ends in the snapshot, want %d", in, clients)
	}

	r := run(t, cfg, "--metrics")
	if r.code != 0 {
		t.Fatalf("--metrics exited %d: %s", r.code, r.stderr)
	}
	series := fmt.Sprintf(`ducknetview_listener_source_connections{local="%s",netns="",process=`, want)
	var line string
	for _, l := range strings.Split(r.stdout, "\n") {
		if strings.HasPrefix(l, series) {
			line = l
		}
	}
	if !strings.HasSuffix(line, fmt.Sprintf(`source="::1"} %d`, clients)) {
		t.Errorf("source series for %s = %q", want, line)
	}
}
