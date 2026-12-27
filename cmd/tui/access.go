package main

import (
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
)

// homeOnly is all that stands between the web UI and the internet: there is no
// password, so a request gets in for coming from this machine, its tailnet or
// the local network, and for nothing else. A tunnel to the internet connects from
// this machine, so who is connecting does not settle that alone.
func homeOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !direct(r) && !served(r) {
			http.Error(w, "only this machine, its tailnet and the local network are let in: open it by its address, or by its tailnet name", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// served is a request tailscale serve passed on for a tailnet peer. Each
// proxy on the way adds the address it was reached from, so a funnel or another
// tunnel leaves an internet one there, wherever in the chain it sits.
func served(r *http.Request) bool {
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !remote.Addr().Unmap().IsLoopback() || !ownHost(r.Host) {
		return false
	}
	if r.Header.Get("Tailscale-Funnel-Request") != "" || r.Header.Get("Cf-Connecting-Ip") != "" {
		return false
	}
	for _, hop := range strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",") {
		from, err := netip.ParseAddr(strings.TrimSpace(hop))
		if err != nil || !inTailnet(from.Unmap()) && !from.Unmap().IsLoopback() {
			return false
		}
	}
	return true
}

// machineName is what the local network calls this machine, without its domain.
var machineName = func() string {
	name, _ := os.Hostname()
	name, _, _ = strings.Cut(strings.ToLower(name), ".")
	return name
}()

// ownHost is a name only this machine or its tailnet answers to. Any other can be
// a stranger's domain repointed at this address, whose page the browser then
// takes for one of ours. That goes for another machine's bare or .local name too,
// which anybody on the same wifi can answer for; .ts.net is Tailscale's alone.
func ownHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	return host == "localhost" || strings.HasSuffix(host, ".ts.net") ||
		machineName != "" && (host == machineName || host == machineName+".local")
}

var relayHeaders = []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Real-Ip", "Forwarded", "Cf-Connecting-Ip"}

var (
	tailnetV4 = netip.MustParsePrefix("100.64.0.0/10")
	tailnetV6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

// direct is a request with no relay in front of it, from this machine, the local
// network or a tailnet peer. A tailnet peer has to have arrived on this machine's own tailnet
// address, since 100.64/10 is also what carrier-grade NAT hands out on some
// networks.
func direct(r *http.Request) bool {
	if !ownHost(r.Host) {
		return false
	}
	for _, h := range relayHeaders {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := remote.Addr().Unmap()
	if ip.IsLoopback() || ip.IsPrivate() && !inTailnet(ip) || ip.IsLinkLocalUnicast() {
		return true
	}
	local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if local == nil {
		return false
	}
	lp, err := netip.ParseAddrPort(local.String())
	if err != nil {
		return false
	}
	return inTailnet(ip) && inTailnet(lp.Addr().Unmap())
}

func inTailnet(ip netip.Addr) bool {
	return tailnetV4.Contains(ip) || tailnetV6.Contains(ip)
}
