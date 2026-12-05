import Foundation
import dnssd

// The implementation of package discovery on Apple's platforms. It uses the
// DNS-SD API rather than raw multicast sockets: iOS allows Bonjour without the
// multicast entitlement, and mDNSResponder handles interface and address
// changes for us.

private let serviceType = "_uniform._tcp"
private let serviceDomain = "local."

private func dnssdError(_ code: DNSServiceErrorType) -> NSError {
    NSError(
        domain: "DNSService",
        code: Int(code),
        userInfo: [NSLocalizedDescriptionKey: "DNS-SD error \(code)"]
    )
}

func makeBrowser() throws -> any Browser { NativeBrowser() }
func makeAdvertiser() throws -> any Advertiser { NativeAdvertiser() }

// MARK: - Browser

final class NativeBrowser: Browser, @unchecked Sendable {
    private let queue = DispatchQueue(label: "dev.uniform.discovery.browser")
    private var browseRef: DNSServiceRef?
    private var resolveRefs: [String: DNSServiceRef] = [:]
    private var addrRefs: [String: DNSServiceRef] = [:]
    private var found: [String: Service] = [:]
    private var started = false
    private var lastError = ""

    func start() throws {
        try queue.sync {
            if started { return }
            var ref: DNSServiceRef?
            let code = serviceType.withCString { type in
                DNSServiceBrowse(
                    &ref, 0, 0, type, serviceDomain,
                    browseReply, Unmanaged.passUnretained(self).toOpaque()
                )
            }
            guard code == kDNSServiceErr_NoError, let ref else {
                throw dnssdError(code)
            }
            let queueError = DNSServiceSetDispatchQueue(ref, queue)
            guard queueError == kDNSServiceErr_NoError else {
                DNSServiceRefDeallocate(ref)
                throw dnssdError(queueError)
            }
            browseRef = ref
            started = true
            lastError = ""
        }
    }

    func services() -> [Service] {
        queue.sync {
            found.values.sorted {
                if $0.name != $1.name { return $0.name < $1.name }
                return $0.port < $1.port
            }
        }
    }

    func err() -> String {
        queue.sync { lastError }
    }

    func close() throws {
        queue.sync {
            for ref in resolveRefs.values { DNSServiceRefDeallocate(ref) }
            for ref in addrRefs.values { DNSServiceRefDeallocate(ref) }
            resolveRefs.removeAll()
            addrRefs.removeAll()
            if let ref = browseRef { DNSServiceRefDeallocate(ref) }
            browseRef = nil
            found.removeAll()
            started = false
        }
    }

    fileprivate func handleBrowse(
        flags: DNSServiceFlags,
        errorCode: DNSServiceErrorType,
        serviceName: UnsafePointer<CChar>?,
        regtype: UnsafePointer<CChar>?,
        replyDomain: UnsafePointer<CChar>?
    ) {
        if errorCode != kDNSServiceErr_NoError {
            lastError = "Browse failed (\(errorCode))"
            return
        }
        guard let serviceName, let regtype, let replyDomain else { return }
        let name = String(cString: serviceName)
        let type = String(cString: regtype)
        let domain = String(cString: replyDomain)
        let key = "\(name)|\(type)|\(domain)"
        if flags & kDNSServiceFlagsAdd != 0 {
            if found[key] == nil {
                found[key] = Service(name: name, hostName: "", port: 0)
                resolve(key: key, name: name, type: type, domain: domain)
            }
        } else {
            found.removeValue(forKey: key)
            cancel(key: key)
        }
    }

    fileprivate func handleResolve(
        ref: DNSServiceRef?,
        errorCode: DNSServiceErrorType,
        hosttarget: UnsafePointer<CChar>?,
        port: UInt16,
        txtLen: UInt16,
        txtRecord: UnsafePointer<UInt8>?
    ) {
        guard let key = resolveRefs.first(where: { $0.value == ref })?.key else { return }
        if let ref {
            DNSServiceRefDeallocate(ref)
            resolveRefs.removeValue(forKey: key)
        }
        if errorCode != kDNSServiceErr_NoError {
            lastError = "Resolve failed (\(errorCode))"
            found.removeValue(forKey: key)
            return
        }
        guard var service = found[key], let hosttarget else { return }
        service.hostName = String(cString: hosttarget)
        service.port = Int(UInt16(bigEndian: port))
        service.txt = txtDictionary(txtLen: txtLen, txtRecord: txtRecord)
        found[key] = service
        startAddrInfo(key: key, hostName: service.hostName)
    }

    fileprivate func handleAddress(
        ref: DNSServiceRef?,
        flags: DNSServiceFlags,
        errorCode: DNSServiceErrorType,
        address: UnsafePointer<sockaddr>?
    ) {
        guard let key = addrRefs.first(where: { $0.value == ref })?.key else { return }
        if errorCode != kDNSServiceErr_NoError {
            lastError = "Address lookup failed (\(errorCode))"
            return
        }
        guard var service = found[key], let address, let text = addressString(address) else {
            return
        }
        if flags & kDNSServiceFlagsAdd != 0 {
            if !service.addresses.contains(text) {
                service.addresses.append(text)
            }
        } else {
            service.addresses.removeAll { $0 == text }
        }
        service.addresses.sort(by: addressComesFirst)
        found[key] = service
    }

    private func resolve(key: String, name: String, type: String, domain: String) {
        var ref: DNSServiceRef?
        let code = name.withCString { cname in
            type.withCString { ctype in
                domain.withCString { cdomain in
                    DNSServiceResolve(
                        &ref, 0, 0, cname, ctype, cdomain,
                        resolveReply, Unmanaged.passUnretained(self).toOpaque()
                    )
                }
            }
        }
        guard code == kDNSServiceErr_NoError, let ref else {
            lastError = "Resolve failed to start (\(code))"
            found.removeValue(forKey: key)
            return
        }
        let queueError = DNSServiceSetDispatchQueue(ref, queue)
        guard queueError == kDNSServiceErr_NoError else {
            DNSServiceRefDeallocate(ref)
            lastError = "Resolve failed to start (\(queueError))"
            found.removeValue(forKey: key)
            return
        }
        resolveRefs[key] = ref
    }

    private func startAddrInfo(key: String, hostName: String) {
        if let ref = addrRefs.removeValue(forKey: key) {
            DNSServiceRefDeallocate(ref)
        }
        guard !hostName.isEmpty else { return }
        var ref: DNSServiceRef?
        let protocolMask = DNSServiceProtocol(kDNSServiceProtocol_IPv4 | kDNSServiceProtocol_IPv6)
        let code = hostName.withCString { host in
            DNSServiceGetAddrInfo(
                &ref, 0, 0, protocolMask, host,
                addressReply, Unmanaged.passUnretained(self).toOpaque()
            )
        }
        guard code == kDNSServiceErr_NoError, let ref else {
            lastError = "Address lookup failed to start (\(code))"
            return
        }
        let queueError = DNSServiceSetDispatchQueue(ref, queue)
        guard queueError == kDNSServiceErr_NoError else {
            DNSServiceRefDeallocate(ref)
            lastError = "Address lookup failed to start (\(queueError))"
            return
        }
        addrRefs[key] = ref
    }

    private func cancel(key: String) {
        if let ref = resolveRefs.removeValue(forKey: key) {
            DNSServiceRefDeallocate(ref)
        }
        if let ref = addrRefs.removeValue(forKey: key) {
            DNSServiceRefDeallocate(ref)
        }
    }
}

private func browseReply(
    _ sdRef: DNSServiceRef?,
    _ flags: DNSServiceFlags,
    _ interfaceIndex: UInt32,
    _ errorCode: DNSServiceErrorType,
    _ serviceName: UnsafePointer<CChar>?,
    _ regtype: UnsafePointer<CChar>?,
    _ replyDomain: UnsafePointer<CChar>?,
    _ context: UnsafeMutableRawPointer?
) {
    guard let context else { return }
    let browser = Unmanaged<NativeBrowser>.fromOpaque(context).takeUnretainedValue()
    browser.handleBrowse(
        flags: flags, errorCode: errorCode,
        serviceName: serviceName, regtype: regtype, replyDomain: replyDomain
    )
}

private func resolveReply(
    _ sdRef: DNSServiceRef?,
    _ flags: DNSServiceFlags,
    _ interfaceIndex: UInt32,
    _ errorCode: DNSServiceErrorType,
    _ fullname: UnsafePointer<CChar>?,
    _ hosttarget: UnsafePointer<CChar>?,
    _ port: UInt16,
    _ txtLen: UInt16,
    _ txtRecord: UnsafePointer<UInt8>?,
    _ context: UnsafeMutableRawPointer?
) {
    guard let context else { return }
    let browser = Unmanaged<NativeBrowser>.fromOpaque(context).takeUnretainedValue()
    browser.handleResolve(
        ref: sdRef, errorCode: errorCode, hosttarget: hosttarget,
        port: port, txtLen: txtLen, txtRecord: txtRecord
    )
}

private func addressReply(
    _ sdRef: DNSServiceRef?,
    _ flags: DNSServiceFlags,
    _ interfaceIndex: UInt32,
    _ errorCode: DNSServiceErrorType,
    _ hostname: UnsafePointer<CChar>?,
    _ address: UnsafePointer<sockaddr>?,
    _ ttl: UInt32,
    _ context: UnsafeMutableRawPointer?
) {
    guard let context else { return }
    let browser = Unmanaged<NativeBrowser>.fromOpaque(context).takeUnretainedValue()
    browser.handleAddress(
        ref: sdRef, flags: flags, errorCode: errorCode, address: address
    )
}

// MARK: - Advertiser

final class NativeAdvertiser: Advertiser, @unchecked Sendable {
    private let queue = DispatchQueue(label: "dev.uniform.discovery.advertiser")
    private var ref: DNSServiceRef?
    private var lastError = ""

    func publish(name: String, port: Int, txt: [String: String]) throws {
        try queue.sync {
            if let ref {
                DNSServiceRefDeallocate(ref)
                self.ref = nil
            }
            guard port > 0, port <= 65535 else {
                throw NSError(
                    domain: "DNSService",
                    code: Int(kDNSServiceErr_BadParam),
                    userInfo: [NSLocalizedDescriptionKey: "invalid port \(port)"]
                )
            }
            let txtData = NetService.data(fromTXTRecord: txt.mapValues { Data($0.utf8) })
            var ref: DNSServiceRef?
            let code = name.withCString { cname in
                serviceType.withCString { ctype in
                    txtData.withUnsafeBytes { raw in
                        DNSServiceRegister(
                            &ref, 0, 0, cname, ctype, serviceDomain, nil,
                            UInt16(port).bigEndian,
                            UInt16(raw.count), raw.baseAddress,
                            registerReply, Unmanaged.passUnretained(self).toOpaque()
                        )
                    }
                }
            }
            guard code == kDNSServiceErr_NoError, let ref else {
                throw dnssdError(code)
            }
            let queueError = DNSServiceSetDispatchQueue(ref, queue)
            guard queueError == kDNSServiceErr_NoError else {
                DNSServiceRefDeallocate(ref)
                throw dnssdError(queueError)
            }
            self.ref = ref
            lastError = ""
        }
    }

    func err() -> String {
        queue.sync { lastError }
    }

    func close() throws {
        queue.sync {
            if let ref { DNSServiceRefDeallocate(ref) }
            ref = nil
        }
    }

    fileprivate func registered(errorCode: DNSServiceErrorType) {
        if errorCode != kDNSServiceErr_NoError {
            lastError = "Registration failed (\(errorCode))"
        }
    }
}

private func registerReply(
    _ sdRef: DNSServiceRef?,
    _ flags: DNSServiceFlags,
    _ errorCode: DNSServiceErrorType,
    _ name: UnsafePointer<CChar>?,
    _ regtype: UnsafePointer<CChar>?,
    _ domain: UnsafePointer<CChar>?,
    _ context: UnsafeMutableRawPointer?
) {
    guard let context else { return }
    let advertiser = Unmanaged<NativeAdvertiser>.fromOpaque(context).takeUnretainedValue()
    advertiser.registered(errorCode: errorCode)
}

// MARK: - Helpers

private func txtDictionary(txtLen: UInt16, txtRecord: UnsafePointer<UInt8>?) -> [String: String] {
    guard let txtRecord, txtLen > 0 else { return [:] }
    let data = Data(bytes: txtRecord, count: Int(txtLen))
    return NetService.dictionary(fromTXTRecord: data).mapValues {
        String(decoding: $0, as: UTF8.self)
    }
}

private func addressString(_ address: UnsafePointer<sockaddr>) -> String? {
    let family = Int32(address.pointee.sa_family)
    let length: socklen_t
    switch family {
    case AF_INET:
        length = socklen_t(MemoryLayout<sockaddr_in>.size)
    case AF_INET6:
        length = socklen_t(MemoryLayout<sockaddr_in6>.size)
    default:
        return nil
    }
    var host = [CChar](repeating: 0, count: Int(NI_MAXHOST))
    let code = getnameinfo(
        address, length, &host, socklen_t(host.count), nil, 0, NI_NUMERICHOST
    )
    guard code == 0 else { return nil }
    return String(cString: host)
}

// IPv4 first: it is the address that works on more networks without a zone.
private func addressComesFirst(_ a: String, _ b: String) -> Bool {
    let a4 = !a.contains(":")
    let b4 = !b.contains(":")
    if a4 != b4 { return a4 }
    return a < b
}
