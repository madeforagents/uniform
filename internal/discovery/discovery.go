// Package discovery advertises and finds Uniform hosts on the local network
// with Bonjour (DNS-SD), which iOS allows without the multicast entitlement
// that raw multicast sockets need.
package discovery

import (
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
)

// Unavailable reports whether err means this platform has no Bonjour
// implementation. Callers hide discovery rather than showing an error.
func Unavailable(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, errors.ErrUnsupported) ||
		strings.Contains(err.Error(), "is not built")
}

// Browser finds hosts that advertise the Uniform service.
//
//mygo:native
type Browser interface {
	io.Closer

	// Start begins browsing for _uniform._tcp services. It does nothing
	// after the first call.
	Start() error
	// Services returns the hosts found so far. The slice is a copy.
	Services() []Service
	// Err returns the last asynchronous browse error, if any.
	Err() string
}

// Advertiser publishes this host on the local network.
//
//mygo:native
type Advertiser interface {
	io.Closer

	// Publish advertises the host as name on port, with txt in its TXT
	// record. It replaces the previous advertisement. Call it after the
	// host's listener starts, with the port it actually bound.
	Publish(name string, port int, txt map[string]string) error
	// Err returns the last asynchronous registration error, if any.
	Err() string
}

// Service is one host found on the local network.
type Service struct {
	// Name is the Bonjour instance name, such as "Uniform · MacBook Pro".
	Name string
	// HostName is the target host name, such as "macbook.local.".
	HostName string
	// Addresses are the resolved addresses, IPv4 first and without ports.
	Addresses []string
	// Port is the TCP port of the host's session server.
	Port int
	// TXT is the service's TXT record.
	TXT map[string]string
}

// Addr returns the host and port to dial, preferring an address another
// device can reach, and falling back to the Bonjour host name while addresses
// are still resolving. It returns "" if the service has no usable endpoint.
func (s Service) Addr() string {
	if s.Port <= 0 || s.Port > 65535 {
		return ""
	}
	best := ""
	bestRank := 10
	for _, address := range s.Addresses {
		if address == "" {
			continue
		}
		if rank := addressRank(address); rank < bestRank {
			best, bestRank = address, rank
		}
	}
	if best != "" {
		return net.JoinHostPort(best, strconv.Itoa(s.Port))
	}
	host := strings.TrimSuffix(s.HostName, ".")
	if host == "" {
		return ""
	}
	return net.JoinHostPort(host, strconv.Itoa(s.Port))
}

// addressRank orders addresses by how likely another device can reach them:
// LAN or public IPv4 first, then IPv4 link-local, IPv6, and loopback last.
func addressRank(address string) int {
	host := address
	if i := strings.LastIndex(host, "%"); i >= 0 {
		host = host[:i]
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return 9
	}
	v4 := ip.To4() != nil
	switch {
	case v4 && !ip.IsLoopback() && !ip.IsLinkLocalUnicast():
		return 0
	case v4 && !ip.IsLoopback():
		return 1
	case !v4 && !ip.IsLoopback() && !ip.IsLinkLocalUnicast():
		return 2
	case !v4 && !ip.IsLoopback():
		return 3
	case v4:
		return 4
	default:
		return 5
	}
}
