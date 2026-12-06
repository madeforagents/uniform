//go:build windows && (amd64 || arm64)

package landsd

import (
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// The DNS-SD API in dnsapi.dll hands the advertisement to the system's
// mDNS responder. That responder is what iOS's Bonjour browser talks to,
// so registering here is enough for the host to appear in Nearby hosts.

const (
	dnsQueryRequestVersion1 = 1
	dnsRequestPending       = 9506
)

type dnsServiceInstance struct {
	pszInstanceName  *uint16
	pszHostName      *uint16
	ip4Address       *uint32
	ip6Address       *byte
	wPort            uint16
	wPriority        uint16
	wWeight          uint16
	dwPropertyCount  uint32
	keys             **uint16
	values           **uint16
	dwInterfaceIndex uint32
}

type dnsServiceRegisterRequest struct {
	version                     uint32
	interfaceIndex              uint32
	pServiceInstance            uintptr
	pRegisterCompletionCallback uintptr
	pQueryContext               uintptr
	hCredentials                uintptr
	unicastEnabled              uint32
	_                           uint32
}

var (
	dnsapi = syscall.NewLazyDLL("dnsapi.dll")

	procDnsServiceConstructInstance = dnsapi.NewProc("DnsServiceConstructInstance")
	procDnsServiceFreeInstance      = dnsapi.NewProc("DnsServiceFreeInstance")
	procDnsServiceRegister          = dnsapi.NewProc("DnsServiceRegister")
	procDnsServiceDeRegister        = dnsapi.NewProc("DnsServiceDeRegister")
)

var (
	advertisersMu sync.Mutex
	advertisers           = make(map[uintptr]*advertiser)
	nextID        uintptr = 1

	callbackOnce sync.Once
	callbackAddr uintptr
)

// Advertiser is one DNS-SD registration. Windows owns the network side; this
// type only builds the instance, waits for the asynchronous completion and
// deregisters on Close.
type advertiser struct {
	id uintptr

	opMu sync.Mutex
	mu   sync.Mutex

	err      string
	req      *dnsServiceRegisterRequest
	instance uintptr
	done     chan struct{}
	closed   bool
	broken   bool
}

// NewAdvertiser makes an advertiser backed by the Windows DNS-SD service.
func NewAdvertiser() (Advertiser, error) {
	for _, p := range []*syscall.LazyProc{
		procDnsServiceConstructInstance,
		procDnsServiceFreeInstance,
		procDnsServiceRegister,
		procDnsServiceDeRegister,
	} {
		if err := p.Find(); err != nil {
			return nil, fmt.Errorf("landsd: Windows DNS-SD is unavailable: %w", errors.ErrUnsupported)
		}
	}
	callbackPtr() // make sure the callback exists before Windows calls it

	id := allocateID()
	a := &advertiser{id: id}
	advertisersMu.Lock()
	advertisers[id] = a
	advertisersMu.Unlock()
	return a, nil
}

// Publish registers the service, replacing any previous registration.
func (a *advertiser) Publish(name string, port int, txt map[string]string) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("landsd: invalid port %d", port)
	}

	a.opMu.Lock()
	defer a.opMu.Unlock()

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("landsd: closed")
	}
	a.mu.Unlock()

	if err := a.deregister(); err != nil {
		return err
	}

	ip := lanIPv4()
	if ip == nil {
		return errors.New("landsd: no LAN IPv4 address to advertise")
	}
	keys, values := txtArrays(txt)
	instance, err := constructInstance(serviceName(name), dnsHostName(), ip, port, keys, values)
	if err != nil {
		return err
	}

	req := &dnsServiceRegisterRequest{
		version:                     dnsQueryRequestVersion1,
		pServiceInstance:            instance,
		pRegisterCompletionCallback: callbackPtr(),
		pQueryContext:               a.id,
	}
	a.mu.Lock()
	a.err = ""
	a.done = nil
	a.req = req
	a.instance = instance
	a.mu.Unlock()

	status, _, lastErr := procDnsServiceRegister.Call(uintptr(unsafe.Pointer(req)), 0)
	if code := uint32(status); code != dnsRequestPending && code != 0 {
		a.mu.Lock()
		a.req = nil
		a.instance = 0
		a.mu.Unlock()
		procDnsServiceFreeInstance.Call(instance)
		return fmt.Errorf("landsd: DnsServiceRegister failed (%d): %v", code, lastErr)
	}
	// Registration completes asynchronously; a failure arrives through Err
	// and the UI's advertiseErr, instead of blocking the start action.
	return nil
}

// Err returns the last asynchronous registration error.
func (a *advertiser) Err() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.err
}

// Close removes the registration and waits briefly for the system to finish.
func (a *advertiser) Close() error {
	a.opMu.Lock()
	defer a.opMu.Unlock()

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	a.mu.Unlock()

	err := a.deregister()
	unregisterAdvertiser(a.id)
	return err
}

func (a *advertiser) deregister() error {
	a.mu.Lock()
	req := a.req
	if req == nil || a.broken {
		a.mu.Unlock()
		return nil
	}
	done := make(chan struct{})
	a.err = ""
	a.done = done
	a.mu.Unlock()

	status, _, lastErr := procDnsServiceDeRegister.Call(uintptr(unsafe.Pointer(req)), 0)
	if code := uint32(status); code != dnsRequestPending && code != 0 {
		a.mu.Lock()
		a.err = fmt.Sprintf("landsd: DnsServiceDeRegister failed (%d): %v", code, lastErr)
		a.broken = true
		a.done = nil
		a.mu.Unlock()
		return errors.New(a.err)
	}
	if !waitDone(done, 800*time.Millisecond) {
		a.mu.Lock()
		a.broken = true
		a.done = nil
		a.mu.Unlock()
		return errors.New("landsd: deregistration timed out")
	}

	a.mu.Lock()
	errText := a.err
	instance := a.instance
	a.mu.Unlock()
	if errText != "" {
		// The system may still hold the instance; leaving it registered
		// until the process exits is safer than freeing memory it may use.
		a.mu.Lock()
		a.broken = true
		a.mu.Unlock()
		return errors.New(errText)
	}

	a.mu.Lock()
	a.instance = 0
	a.req = nil
	a.mu.Unlock()
	if instance != 0 {
		procDnsServiceFreeInstance.Call(instance)
	}
	return nil
}

func (a *advertiser) complete(status uint32) {
	a.mu.Lock()
	if status != 0 {
		a.err = fmt.Sprintf("landsd: DNS-SD operation failed (status %d)", status)
	}
	ch := a.done
	a.done = nil
	a.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

func allocateID() uintptr {
	advertisersMu.Lock()
	defer advertisersMu.Unlock()
	if nextID == 0 {
		nextID = 1
	}
	id := nextID
	nextID++
	return id
}

func unregisterAdvertiser(id uintptr) {
	advertisersMu.Lock()
	delete(advertisers, id)
	advertisersMu.Unlock()
}

func findAdvertiser(id uintptr) *advertiser {
	advertisersMu.Lock()
	defer advertisersMu.Unlock()
	return advertisers[id]
}

func callbackPtr() uintptr {
	callbackOnce.Do(func() {
		callbackAddr = syscall.NewCallback(registerComplete)
	})
	return callbackAddr
}

func registerComplete(status uint32, context uintptr, instance uintptr) uintptr {
	if instance != 0 {
		procDnsServiceFreeInstance.Call(instance)
	}
	if a := findAdvertiser(context); a != nil {
		a.complete(status)
	}
	return 0
}

func constructInstance(service, host string, ip net.IP, port int, keys, values []*uint16) (uintptr, error) {
	svc, err := syscall.UTF16PtrFromString(service)
	if err != nil {
		return 0, fmt.Errorf("landsd: service name: %w", err)
	}
	hst, err := syscall.UTF16PtrFromString(host)
	if err != nil {
		return 0, fmt.Errorf("landsd: host name: %w", err)
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return 0, errors.New("landsd: no IPv4 address")
	}
	ipValue := uint32(ip4[0])<<24 | uint32(ip4[1])<<16 | uint32(ip4[2])<<8 | uint32(ip4[3])

	var keysPtr, valuesPtr uintptr
	if len(keys) > 0 {
		keysPtr = uintptr(unsafe.Pointer(&keys[0]))
		valuesPtr = uintptr(unsafe.Pointer(&values[0]))
	}

	instance, _, lastErr := procDnsServiceConstructInstance.Call(
		uintptr(unsafe.Pointer(svc)),
		uintptr(unsafe.Pointer(hst)),
		uintptr(unsafe.Pointer(&ipValue)),
		0,
		uintptr(port),
		0,
		0,
		uintptr(len(keys)),
		keysPtr,
		valuesPtr,
	)
	runtime.KeepAlive(svc)
	runtime.KeepAlive(hst)
	runtime.KeepAlive(keys)
	runtime.KeepAlive(values)
	if instance == 0 {
		return 0, fmt.Errorf("landsd: DnsServiceConstructInstance failed: %v", lastErr)
	}
	return instance, nil
}

func txtArrays(txt map[string]string) (keys, values []*uint16) {
	names := make([]string, 0, len(txt))
	for key := range txt {
		names = append(names, key)
	}
	sort.Strings(names)
	keys = make([]*uint16, 0, len(names))
	values = make([]*uint16, 0, len(names))
	for _, key := range names {
		k, err := syscall.UTF16PtrFromString(key)
		if err != nil {
			continue
		}
		v, err := syscall.UTF16PtrFromString(txt[key])
		if err != nil {
			continue
		}
		keys = append(keys, k)
		values = append(values, v)
	}
	return keys, values
}

func serviceName(name string) string {
	name = strings.TrimSpace(strings.TrimSuffix(name, "."))
	if name == "" {
		name = "Uniform"
	}
	return name + "._uniform._tcp.local"
}

func dnsHostName() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "uniform"
	}
	host = strings.TrimSuffix(host, ".")
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i]
	}
	var b strings.Builder
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	label := strings.Trim(b.String(), "-")
	if label == "" {
		label = "uniform"
	}
	if len(label) > 63 {
		label = label[:63]
	}
	return label + ".local"
}

func lanIPv4() net.IP {
	// A UDP dial picks the interface with the default route without sending
	// a packet.
	if conn, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		ip := conn.LocalAddr().(*net.UDPAddr).IP.To4()
		_ = conn.Close()
		if ip != nil && !ip.IsLoopback() {
			return ip
		}
	}

	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			if ip := ipnet.IP.To4(); ip != nil && !ip.IsLoopback() {
				return ip
			}
		}
	}
	return nil
}

func waitDone(ch chan struct{}, timeout time.Duration) bool {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-t.C:
		return false
	}
}
