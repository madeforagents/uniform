// Package landsd publishes the host with the system's DNS-SD responder on
// platforms where MyGo's Bonjour native module is unavailable. Windows uses
// the DNS-SD API in dnsapi.dll, so iOS clients can discover the host with
// the same Bonjour browser they already use.
package landsd

// Advertiser publishes this host on the local network. Its methods mirror
// discovery.Advertiser, so an implementation can stand in for the native
// module.
type Advertiser interface {
	// Publish advertises the host as name on port, with txt in its TXT
	// record. It replaces the previous advertisement.
	Publish(name string, port int, txt map[string]string) error
	// Err returns the last asynchronous registration error, if any.
	Err() string
	// Close removes the advertisement.
	Close() error
}
