package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"syscall"
)

const (
	// NetworkPolicyAllowAll does not restrict the destinations a client may connect to. This is the default, so that
	// the behavior of Gatus is unchanged unless a network policy is configured.
	NetworkPolicyAllowAll = "allow-all"

	// NetworkPolicyAllowPrivate allows connecting to public and private destinations, but never to loopback,
	// unspecified, link-local or cloud metadata addresses
	NetworkPolicyAllowPrivate = "allow-private"

	// NetworkPolicyPublicOnly only allows connecting to public destinations
	NetworkPolicyPublicOnly = "public-only"

	// DefaultMaxBodySize is the default maximum number of bytes of a response body that are read
	DefaultMaxBodySize int64 = 1 << 20
)

var (
	// ErrDestinationNotAllowed is the error returned when a connection is refused by the network policy
	ErrDestinationNotAllowed = errors.New("destination not allowed by network policy")

	ErrInvalidNetworkPolicy = errors.New("invalid network policy: must be one of allow-all, allow-private or public-only")
	ErrInvalidMaxBodySize   = errors.New("invalid max-body-size: must not be negative")

	// testAllowedDialAddress is only set by tests, to allow connecting to some local test servers despite the network
	// policy (e.g. to test that redirects to forbidden destinations are refused)
	testAllowedDialAddress func(address string) bool

	// metadataAddresses are the addresses of cloud metadata services that are not already link-local
	metadataAddresses = []netip.Addr{
		netip.MustParseAddr("fd00:ec2::254"),   // AWS (IPv6)
		netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud
		netip.MustParseAddr("192.0.0.192"),     // Oracle Cloud
		netip.MustParseAddr("168.63.129.16"),   // Azure WireServer / platform metadata
	}

	// nonPublicPrefixes are the prefixes that are never considered public, in addition to the addresses classified by
	// the netip.Addr methods (loopback, unspecified, link-local, private, multicast)
	nonPublicPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),          // "this network"
		netip.MustParsePrefix("100.64.0.0/10"),      // carrier-grade NAT
		netip.MustParsePrefix("192.0.0.0/24"),       // IETF protocol assignments
		netip.MustParsePrefix("192.0.2.0/24"),       // documentation
		netip.MustParsePrefix("198.18.0.0/15"),      // benchmarking
		netip.MustParsePrefix("198.51.100.0/24"),    // documentation
		netip.MustParsePrefix("203.0.113.0/24"),     // documentation
		netip.MustParsePrefix("240.0.0.0/4"),        // reserved, including the broadcast address 255.255.255.255
		netip.MustParsePrefix("2001:db8::/32"),      // documentation
		netip.MustParsePrefix("64:ff9b:1::/48"),     // local-use IPv4/IPv6 translation, checked through its embedded IPv4 address
		netip.MustParsePrefix("100::/64"),           // discard-only
		netip.MustParsePrefix("fec0::/10"),          // deprecated site-local
		netip.MustParsePrefix("2001:10::/28"),       // deprecated ORCHID
		netip.MustParsePrefix("2001:20::/28"),       // ORCHIDv2
		netip.MustParsePrefix("::/128"),             // unspecified
		netip.MustParsePrefix("::ffff:0:0:0/96"),    // IPv4-translated
		netip.MustParsePrefix("::/96"),              // deprecated IPv4-compatible, checked through its embedded IPv4 address
		netip.MustParsePrefix("2002::/16"),          // 6to4, checked through its embedded IPv4 address below
		netip.MustParsePrefix("64:ff9b::/96"),       // NAT64, checked through its embedded IPv4 address below
		netip.MustParsePrefix("2001::/32"),          // Teredo
		netip.MustParsePrefix("ff00::/8"),           // multicast
		netip.MustParsePrefix("fc00::/7"),           // unique local
		netip.MustParsePrefix("fe80::/10"),          // link-local
		netip.MustParsePrefix("::1/128"),            // loopback
		netip.MustParsePrefix("127.0.0.0/8"),        // loopback
		netip.MustParsePrefix("169.254.0.0/16"),     // link-local, including 169.254.169.254
		netip.MustParsePrefix("224.0.0.0/4"),        // multicast
		netip.MustParsePrefix("10.0.0.0/8"),         // private
		netip.MustParsePrefix("172.16.0.0/12"),      // private
		netip.MustParsePrefix("192.168.0.0/16"),     // private
		netip.MustParsePrefix("255.255.255.255/32"), // broadcast
	}
)

// IsValidNetworkPolicy returns whether the network policy passed is valid. An empty network policy is valid and means
// that the default network policy applies.
func IsValidNetworkPolicy(networkPolicy string) bool {
	switch networkPolicy {
	case "", NetworkPolicyAllowAll, NetworkPolicyAllowPrivate, NetworkPolicyPublicOnly:
		return true
	}
	return false
}

// IsAddressAllowedByNetworkPolicy returns whether connecting to the address passed is allowed by the network policy
func IsAddressAllowedByNetworkPolicy(networkPolicy string, addr netip.Addr) bool {
	switch networkPolicy {
	case "", NetworkPolicyAllowAll:
		return true
	case NetworkPolicyAllowPrivate:
		return !isAlwaysForbiddenAddress(addr)
	case NetworkPolicyPublicOnly:
		return isPublicAddress(addr)
	}
	// Unknown network policies are rejected during validation; fail closed
	return false
}

// isAlwaysForbiddenAddress returns whether the address is a loopback, unspecified, link-local or cloud metadata address
func isAlwaysForbiddenAddress(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if !addr.IsValid() {
		return true
	}
	for _, embedded := range embeddedIPv4Addresses(addr) {
		if isAlwaysForbiddenAddress(embedded) {
			return true
		}
	}
	if addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() {
		return true
	}
	if addr.Is4() && netip.MustParsePrefix("0.0.0.0/8").Contains(addr) {
		// Connecting to 0.0.0.0/8 reaches the local host on some systems
		return true
	}
	for _, metadataAddress := range metadataAddresses {
		if addr == metadataAddress {
			return true
		}
	}
	return false
}

// isPublicAddress returns whether the address is a public unicast address
func isPublicAddress(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if !addr.IsValid() || isAlwaysForbiddenAddress(addr) {
		return false
	}
	for _, embedded := range embeddedIPv4Addresses(addr) {
		if !isPublicAddress(embedded) {
			return false
		}
	}
	if nat64Prefix.Contains(addr) || sixToFourPrefix.Contains(addr) {
		// Public if the embedded IPv4 address is public; the other prefixes with embedded IPv4 addresses (IPv4-compatible,
		// local-use NAT64) are never public
		return true
	}
	if addr.IsPrivate() || addr.IsMulticast() || !addr.IsGlobalUnicast() {
		return false
	}
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

var (
	ipv4CompatiblePrefix = netip.MustParsePrefix("::/96")
	nat64Prefix          = netip.MustParsePrefix("64:ff9b::/96")
	localNAT64Prefix     = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFourPrefix      = netip.MustParsePrefix("2002::/16")
)

// embeddedIPv4Addresses returns the IPv4 addresses that may be embedded in an IPv6 address: IPv4-compatible (::/96),
// NAT64 (64:ff9b::/96), local-use NAT64 (64:ff9b:1::/48, both in the /96 layout and in the RFC 6052 /48 layout) and
// 6to4 (2002::/16). IPv4-mapped addresses are handled by netip.Addr.Unmap.
func embeddedIPv4Addresses(addr netip.Addr) []netip.Addr {
	if !addr.Is6() {
		return nil
	}
	b := addr.As16()
	last32 := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
	switch {
	case ipv4CompatiblePrefix.Contains(addr), nat64Prefix.Contains(addr):
		return []netip.Addr{last32}
	case localNAT64Prefix.Contains(addr):
		// The operator chooses the layout: a /96 prefix inside 64:ff9b:1::/48 (IPv4 address in the last 32 bits) or the
		// /48 layout of RFC 6052 (IPv4 address in bits 48-63 and 72-87). Check every layout the address may use.
		rfc6052 := netip.AddrFrom4([4]byte{b[6], b[7], b[9], b[10]})
		switch {
		case b[6]|b[7]|b[8]|b[9]|b[10]|b[11] == 0:
			return []netip.Addr{last32}
		case b[12]|b[13]|b[14]|b[15] == 0:
			return []netip.Addr{rfc6052}
		}
		return []netip.Addr{last32, rfc6052}
	case sixToFourPrefix.Contains(addr):
		return []netip.Addr{netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})}
	}
	return nil
}

// GetNetworkPolicy returns the network policy of the client configuration
func (c *Config) GetNetworkPolicy() string {
	if c == nil || len(c.NetworkPolicy) == 0 {
		return NetworkPolicyAllowAll
	}
	return c.NetworkPolicy
}

// HasRestrictiveNetworkPolicy returns whether the client configuration restricts the destinations it may connect to
func (c *Config) HasRestrictiveNetworkPolicy() bool {
	return c.GetNetworkPolicy() != NetworkPolicyAllowAll
}

// IsAddressAllowed returns whether the network policy of the client configuration allows connecting to the address
func (c *Config) IsAddressAllowed(addr netip.Addr) bool {
	return IsAddressAllowedByNetworkPolicy(c.GetNetworkPolicy(), addr)
}

// GetMaxBodySize returns the maximum number of bytes of a response body that are read
func (c *Config) GetMaxBodySize() int64 {
	if c == nil || c.MaxBodySize <= 0 {
		return DefaultMaxBodySize
	}
	return c.MaxBodySize
}

// checkDialedAddress returns ErrDestinationNotAllowed if the network policy does not allow connecting to the address,
// which must be an IP address (with an optional port), as passed to net.Dialer.Control after name resolution
func (c *Config) checkDialedAddress(address string) error {
	if testAllowedDialAddress != nil && testAllowedDialAddress(address) {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !c.IsAddressAllowed(addr) {
		return ErrDestinationNotAllowed
	}
	return nil
}

// control is used as net.Dialer.Control to enforce the network policy. Because it is called with the address that is
// about to be connected to, i.e. after name resolution, it cannot be bypassed through DNS rebinding.
func (c *Config) control(_, address string, _ syscall.RawConn) error {
	return c.checkDialedAddress(address)
}

// dialer returns a net.Dialer that enforces the network policy of the client configuration, with the client timeout,
// and with the custom DNS resolver of the client configuration if withCustomDNSResolver is true
func (c *Config) dialer(withCustomDNSResolver bool) *net.Dialer {
	d := &net.Dialer{Timeout: c.Timeout}
	if c.HasRestrictiveNetworkPolicy() {
		d.Control = c.control
	}
	if withCustomDNSResolver && c.HasCustomDNSResolver() {
		if dnsResolver, err := c.parseDNSResolver(); err == nil {
			d.Resolver = &net.Resolver{
				PreferGo: true,
				Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
					resolverDialer := net.Dialer{}
					return resolverDialer.DialContext(ctx, dnsResolver.Protocol, dnsResolver.Host+":"+dnsResolver.Port)
				},
			}
		}
	}
	return d
}

// checkHost resolves the host and returns ErrDestinationNotAllowed if the network policy does not allow connecting to
// any of its addresses.
//
// This is only used where the connection is not established by a dialer that enforces the network policy, e.g. when
// connecting through a proxy or a tunnel, or for protocols whose library does not accept a custom dialer.
func (c *Config) checkHost(ctx context.Context, host string) error {
	if !c.HasRestrictiveNetworkPolicy() {
		return nil
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !c.IsAddressAllowed(addr) {
			return ErrDestinationNotAllowed
		}
		return nil
	}
	resolver := net.DefaultResolver
	if d := c.dialer(true); d.Resolver != nil {
		resolver = d.Resolver
	}
	addrs, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("failed to resolve host: %w", err)
	}
	if len(addrs) == 0 {
		return ErrDestinationNotAllowed
	}
	for _, addr := range addrs {
		if !c.IsAddressAllowed(addr) {
			return ErrDestinationNotAllowed
		}
	}
	return nil
}

// checkHostOfAddress calls checkHost with the host of an address in the host:port format
func (c *Config) checkHostOfAddress(ctx context.Context, address string) error {
	if !c.HasRestrictiveNetworkPolicy() {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	return c.checkHost(ctx, host)
}

// limitedWriter is an io.Writer that silently discards everything past the first n bytes written to it
type limitedWriter struct {
	w io.Writer
	n int64
}

func (lw *limitedWriter) Write(p []byte) (int, error) {
	length := len(p)
	if lw.n <= 0 {
		return length, nil
	}
	if int64(len(p)) > lw.n {
		p = p[:lw.n]
	}
	written, err := lw.w.Write(p)
	lw.n -= int64(written)
	if err != nil {
		return written, err
	}
	return length, nil
}
