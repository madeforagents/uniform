package main

import (
	"net"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"uniform/internal/discovery"
	"uniform/internal/landsd"
	"uniform/locales"
)

// startDiscovery starts browsing for hosts on the local network. It is safe to
// call more than once; switching back to Listen stops the browser.
func (a *App) startDiscovery() {
	a.mu.Lock()
	if a.discoveryOff || a.browser != nil {
		a.mu.Unlock()
		return
	}
	browser, err := discovery.NewBrowser()
	if err != nil {
		if !discovery.Unavailable(err) {
			a.discoveryErr = err.Error()
		}
		a.mu.Unlock()
		a.invalidate()
		return
	}
	a.browser = browser
	a.discoveryErr = ""
	a.mu.Unlock()

	if err := browser.Start(); err != nil {
		_ = browser.Close()
		a.mu.Lock()
		if a.browser == browser {
			a.browser = nil
		}
		a.discoveryErr = err.Error()
		a.mu.Unlock()
	}
	a.invalidate()
}

// stopDiscovery stops browsing. The next Connect starts a fresh browser.
func (a *App) stopDiscovery() {
	a.mu.Lock()
	browser := a.browser
	a.browser = nil
	a.discoveryErr = ""
	a.mu.Unlock()
	if browser != nil {
		_ = browser.Close()
	}
}

// startAdvertising publishes the running host under the name of this Mac. A
// loopback-only listener is not advertised: other devices could not reach it.
func (a *App) startAdvertising(addr string, live bool) {
	if a.discoveryOff || !advertiseable(addr) {
		return
	}
	port := addrPort(addr)
	if port == 0 {
		return
	}
	name := advertiseInstance()
	advertiser, err := discovery.NewAdvertiser()
	if err != nil && discovery.Unavailable(err) {
		// The Bonjour native module only runs on Apple platforms; on
		// Windows the system DNS-SD responder does the same job.
		if local, localErr := landsd.NewAdvertiser(); localErr == nil {
			advertiser, err = local, nil
		} else {
			err = localErr
		}
	}
	if err != nil {
		if !discovery.Unavailable(err) {
			a.mu.Lock()
			a.advertiseErr = err.Error()
			a.mu.Unlock()
			a.invalidate()
		}
		return
	}
	txt := map[string]string{"v": "1"}
	if live {
		txt["live"] = "1"
	}
	if err := advertiser.Publish(name, port, txt); err != nil {
		_ = advertiser.Close()
		a.mu.Lock()
		a.advertiseErr = err.Error()
		a.mu.Unlock()
		a.invalidate()
		return
	}

	a.mu.Lock()
	old := a.advertiser
	a.advertiser = advertiser
	a.advertiseName = name
	a.advertiseErr = ""
	a.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	a.invalidate()
}

// stopAdvertising removes this host from the local network.
func (a *App) stopAdvertising() {
	a.mu.Lock()
	advertiser := a.advertiser
	a.advertiser = nil
	a.advertiseName = ""
	a.advertiseErr = ""
	a.mu.Unlock()
	if advertiser != nil {
		_ = advertiser.Close()
	}
}

// advertiseable reports whether a listener address is reachable from another
// device on the local network.
func advertiseable(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	switch host {
	case "127.0.0.1", "::1", "localhost":
		return false
	}
	return true
}

func addrPort(addr string) int {
	_, text, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(text)
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

// advertiseInstance is the Bonjour instance name shown to other devices. DNS-SD
// limits an instance name to 63 bytes.
func advertiseInstance() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		host = "Mac"
	}
	host = strings.TrimSuffix(host, ".local")
	name := "Uniform · " + host
	for len(name) > 63 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name
}

// usableHosts drops services that have not resolved to an address, and
// duplicate endpoints.
func usableHosts(services []discovery.Service) []discovery.Service {
	seen := make(map[string]bool, len(services))
	out := make([]discovery.Service, 0, len(services))
	for _, service := range services {
		if version := service.TXT["v"]; version != "" && version != "1" {
			continue
		}
		addr := service.Addr()
		if addr == "" || seen[addr] {
			continue
		}
		seen[addr] = true
		out = append(out, service)
	}
	return out
}

func advertiseState(s viewState, l locales.Messages) string {
	if s.advertising {
		return l.AdvertisingAs(s.advertiseName)
	}
	return l.DiscoveryOff()
}
