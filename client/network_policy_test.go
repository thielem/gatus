package client

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestIsValidNetworkPolicy(t *testing.T) {
	for _, policy := range []string{"", NetworkPolicyAllowAll, NetworkPolicyAllowPrivate, NetworkPolicyPublicOnly} {
		if !IsValidNetworkPolicy(policy) {
			t.Errorf("expected %q to be valid", policy)
		}
	}
	for _, policy := range []string{"public", "private", "ALLOW-ALL", "deny"} {
		if IsValidNetworkPolicy(policy) {
			t.Errorf("expected %q to be invalid", policy)
		}
	}
	config := &Config{NetworkPolicy: "public"}
	if err := config.ValidateAndSetDefaults(); !errors.Is(err, ErrInvalidNetworkPolicy) {
		t.Errorf("expected ErrInvalidNetworkPolicy, got %v", err)
	}
	config = &Config{MaxBodySize: -1}
	if err := config.ValidateAndSetDefaults(); !errors.Is(err, ErrInvalidMaxBodySize) {
		t.Errorf("expected ErrInvalidMaxBodySize, got %v", err)
	}
}

func TestIsAddressAllowedByNetworkPolicy(t *testing.T) {
	scenarios := []struct {
		address                            string
		allowAll, allowPrivate, publicOnly bool
	}{
		// Public
		{"1.1.1.1", true, true, true},
		{"8.8.8.8", true, true, true},
		{"2606:4700:4700::1111", true, true, true},
		{"::ffff:1.1.1.1", true, true, true},
		{"64:ff9b::101:101", true, true, true}, // NAT64 of 1.1.1.1
		// Loopback
		{"127.0.0.1", true, false, false},
		{"127.255.0.1", true, false, false},
		{"::1", true, false, false},
		{"::ffff:127.0.0.1", true, false, false},
		{"64:ff9b::7f00:1", true, false, false}, // NAT64 of 127.0.0.1
		{"2002:7f00:1::", true, false, false},   // 6to4 of 127.0.0.1
		// Unspecified
		{"0.0.0.0", true, false, false},
		{"0.1.2.3", true, false, false},
		{"::", true, false, false},
		// Link-local, including cloud metadata
		{"169.254.169.254", true, false, false},
		{"169.254.1.1", true, false, false},
		{"::ffff:169.254.169.254", true, false, false},
		{"fe80::1", true, false, false},
		{"fe80::1%en0", true, false, false},
		{"fd00:ec2::254", true, false, false},
		{"100.100.100.200", true, false, false},
		{"192.0.0.192", true, false, false},
		{"168.63.129.16", true, false, false}, // Azure WireServer
		{"::ffff:168.63.129.16", true, false, false},
		{"64:ff9b::a83f:8110", true, false, false}, // NAT64 of 168.63.129.16
		// IPv4-compatible (deprecated) and local-use NAT64 addresses, by their embedded IPv4 address
		{"::7f00:1", true, false, false},               // ::127.0.0.1
		{"::a9fe:a9fe", true, false, false},            // ::169.254.169.254
		{"::a83f:8110", true, false, false},            // ::168.63.129.16
		{"::a00:1", true, true, false},                 // ::10.0.0.1
		{"::101:101", true, true, false},               // ::1.1.1.1, never public
		{"64:ff9b:1::7f00:1", true, false, false},      // local-use NAT64 (/96 layout) of 127.0.0.1
		{"64:ff9b:1:7f00:0:100::", true, false, false}, // local-use NAT64 (/48 layout) of 127.0.0.1
		{"64:ff9b:1:a9fe:a9:fe00::", true, false, false},
		{"64:ff9b:1::a00:1", true, false, false},                   // local-use NAT64 is always forbidden
		{"64:ff9b:1::101:101", true, false, false},                 // whatever the embedded address
		{"64:ff9b:1:808:a9:fea9:fe01:101", true, false, false},     // /64 layout of 169.254.169.254
		{"64:ff9b:1:ffff:ffff:ffff:ffff:ffff", true, false, false}, // end of the prefix
		{"2002:a9fe:a9fe::", true, false, false},                   // 6to4 of 169.254.169.254
		{"2002:a00:1::", true, true, false},                        // 6to4 of 10.0.0.1
		{"2002:101:101::", true, true, true},                       // 6to4 of 1.1.1.1
		// Private
		{"10.0.0.1", true, true, false},
		{"172.16.0.1", true, true, false},
		{"172.31.255.255", true, true, false},
		{"192.168.1.1", true, true, false},
		{"::ffff:10.0.0.1", true, true, false},
		{"64:ff9b::a00:1", true, true, false}, // NAT64 of 10.0.0.1
		{"fd12:3456::1", true, true, false},   // ULA
		{"fc00::1", true, true, false},        // ULA
		// Carrier-grade NAT
		{"100.64.0.1", true, true, false},
		{"100.127.255.255", true, true, false},
		// Multicast and broadcast
		{"224.0.0.251", true, false, false}, // link-local multicast
		{"239.255.255.250", true, true, false},
		{"ff02::fb", true, false, false}, // link-local multicast
		{"ff05::1", true, true, false},
		{"255.255.255.255", true, true, false},
		// Reserved and documentation
		{"240.0.0.1", true, true, false},
		{"192.0.2.1", true, true, false},
		{"198.18.0.1", true, true, false},
		{"2001:db8::1", true, true, false},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.address, func(t *testing.T) {
			addr := netip.MustParseAddr(scenario.address)
			if allowed := IsAddressAllowedByNetworkPolicy(NetworkPolicyAllowAll, addr); allowed != scenario.allowAll {
				t.Errorf("allow-all: expected %v, got %v", scenario.allowAll, allowed)
			}
			if allowed := IsAddressAllowedByNetworkPolicy("", addr); allowed != scenario.allowAll {
				t.Errorf("default: expected %v, got %v", scenario.allowAll, allowed)
			}
			if allowed := IsAddressAllowedByNetworkPolicy(NetworkPolicyAllowPrivate, addr); allowed != scenario.allowPrivate {
				t.Errorf("allow-private: expected %v, got %v", scenario.allowPrivate, allowed)
			}
			if allowed := IsAddressAllowedByNetworkPolicy(NetworkPolicyPublicOnly, addr); allowed != scenario.publicOnly {
				t.Errorf("public-only: expected %v, got %v", scenario.publicOnly, allowed)
			}
		})
	}
	if IsAddressAllowedByNetworkPolicy("unknown", netip.MustParseAddr("1.1.1.1")) {
		t.Error("expected unknown network policy to fail closed")
	}
	if IsAddressAllowedByNetworkPolicy(NetworkPolicyAllowPrivate, netip.Addr{}) || IsAddressAllowedByNetworkPolicy(NetworkPolicyPublicOnly, netip.Addr{}) {
		t.Error("expected invalid address not to be allowed")
	}
}

func newPolicyConfig(t *testing.T, networkPolicy string) *Config {
	config := &Config{Timeout: 2 * time.Second, NetworkPolicy: networkPolicy}
	if err := config.ValidateAndSetDefaults(); err != nil {
		t.Fatal(err)
	}
	return config
}

func expectNetworkPolicyError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected the connection to be refused by the network policy, got no error")
	}
	if !errors.Is(err, ErrDestinationNotAllowed) && !strings.Contains(err.Error(), ErrDestinationNotAllowed.Error()) {
		t.Fatalf("expected the connection to be refused by the network policy, got %v", err)
	}
}

func TestNetworkPolicy_HTTP(t *testing.T) {
	var numberOfRequests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		numberOfRequests++
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	for _, policy := range []string{NetworkPolicyPublicOnly, NetworkPolicyAllowPrivate} {
		t.Run(policy, func(t *testing.T) {
			config := newPolicyConfig(t, policy)
			for _, url := range []string{
				server.URL,                       // loopback IP
				"http://localhost:" + port,       // name resolving to loopback (DNS rebinding)
				"http://169.254.169.254/latest/", // cloud metadata
				"http://[fd00:ec2::254]/latest/", // cloud metadata (IPv6)
				"http://0.0.0.0:" + port,         // unspecified
			} {
				request, _ := http.NewRequest("GET", url, http.NoBody)
				response, err := config.getHTTPClient().Do(request)
				if response != nil {
					_ = response.Body.Close()
				}
				expectNetworkPolicyError(t, err)
			}
		})
	}
	t.Run("public-only-private-ip", func(t *testing.T) {
		config := newPolicyConfig(t, NetworkPolicyPublicOnly)
		for _, url := range []string{"http://10.255.255.1/", "http://192.168.255.254/", "http://100.64.0.1/", "http://[fd12::1]/"} {
			request, _ := http.NewRequest("GET", url, http.NoBody)
			response, err := config.getHTTPClient().Do(request)
			if response != nil {
				_ = response.Body.Close()
			}
			expectNetworkPolicyError(t, err)
		}
	})
	if numberOfRequests != 0 {
		t.Errorf("expected no request to reach the server, got %d", numberOfRequests)
	}
	t.Run("allow-all", func(t *testing.T) {
		config := newPolicyConfig(t, NetworkPolicyAllowAll)
		response, err := config.getHTTPClient().Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if numberOfRequests != 1 {
			t.Errorf("expected the request to reach the server, got %d requests", numberOfRequests)
		}
	})
}

func TestNetworkPolicy_HTTPRedirectToForbiddenDestination(t *testing.T) {
	var reachedForbiddenServer bool
	forbiddenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reachedForbiddenServer = true
		w.WriteHeader(http.StatusOK)
	}))
	defer forbiddenServer.Close()
	redirectingServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, forbiddenServer.URL+"/internal", http.StatusFound)
	}))
	defer redirectingServer.Close()
	// Pretend that the redirecting server is an allowed (public) destination
	testAllowedDialAddress = func(address string) bool { return address == redirectingServer.Listener.Addr().String() }
	defer func() { testAllowedDialAddress = nil }()
	config := newPolicyConfig(t, NetworkPolicyPublicOnly)
	response, err := config.getHTTPClient().Get(redirectingServer.URL)
	if response != nil {
		_ = response.Body.Close()
	}
	expectNetworkPolicyError(t, err)
	if reachedForbiddenServer {
		t.Error("expected the redirect to the forbidden destination not to be followed")
	}
}

func TestNetworkPolicy_HTTPProxy(t *testing.T) {
	var proxiedRequests int
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxiedRequests++
		w.WriteHeader(http.StatusOK)
	}))
	defer proxy.Close()
	testAllowedDialAddress = func(address string) bool { return address == proxy.Listener.Addr().String() }
	defer func() { testAllowedDialAddress = nil }()
	config := &Config{Timeout: 2 * time.Second, NetworkPolicy: NetworkPolicyPublicOnly, ProxyURL: proxy.URL}
	if err := config.ValidateAndSetDefaults(); err != nil {
		t.Fatal(err)
	}
	// The destination is checked even though the dialer only connects to the proxy
	for _, url := range []string{"http://127.0.0.1:1234/", "http://localhost:1234/", "http://169.254.169.254/"} {
		response, err := config.getHTTPClient().Get(url)
		if response != nil {
			_ = response.Body.Close()
		}
		expectNetworkPolicyError(t, err)
	}
	if proxiedRequests != 0 {
		t.Errorf("expected no request to be sent to the proxy, got %d", proxiedRequests)
	}
}

func TestNetworkPolicy_TCPAndUDP(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	udpConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udpConn.Close()
	for _, policy := range []string{NetworkPolicyPublicOnly, NetworkPolicyAllowPrivate} {
		config := newPolicyConfig(t, policy)
		if connected, _ := CanCreateNetworkConnection("tcp", listener.Addr().String(), "", config); connected {
			t.Errorf("%s: expected TCP connection to loopback to be refused", policy)
		}
		if connected, _ := CanCreateNetworkConnection("udp", udpConn.LocalAddr().String(), "", config); connected {
			t.Errorf("%s: expected UDP connection to loopback to be refused", policy)
		}
	}
	if connected, _ := CanCreateNetworkConnection("tcp", listener.Addr().String(), "", newPolicyConfig(t, NetworkPolicyAllowAll)); !connected {
		t.Error("allow-all: expected TCP connection to loopback to be allowed")
	}
}

func TestNetworkPolicy_TLSAndStartTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	address := server.Listener.Addr().String()
	config := newPolicyConfig(t, NetworkPolicyPublicOnly)
	connected, _, _, err := CanPerformTLS(address, "", config)
	if connected {
		t.Error("expected TLS connection to be refused")
	}
	expectNetworkPolicyError(t, err)
	connected, _, err = CanPerformStartTLS(address, config)
	if connected {
		t.Error("expected STARTTLS connection to be refused")
	}
	expectNetworkPolicyError(t, err)
	config.DNSResolver = "tcp://127.0.0.1:53"
	_, _, err = CanPerformStartTLS("localhost:25", config)
	expectNetworkPolicyError(t, err)
}

func TestNetworkPolicy_SSH(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	config := newPolicyConfig(t, NetworkPolicyAllowPrivate)
	_, _, err = CheckSSHBanner(listener.Addr().String(), config)
	expectNetworkPolicyError(t, err)
	_, _, err = CanCreateSSHConnection(listener.Addr().String(), "user", "password", "", config)
	expectNetworkPolicyError(t, err)
}

func TestNetworkPolicy_WebSocket(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	config := newPolicyConfig(t, NetworkPolicyPublicOnly)
	_, _, err := QueryWebSocket("ws"+strings.TrimPrefix(server.URL, "http"), "body", nil, config)
	expectNetworkPolicyError(t, err)
}

func TestNetworkPolicy_DNS(t *testing.T) {
	config := newPolicyConfig(t, NetworkPolicyPublicOnly)
	for _, server := range []string{"127.0.0.1:53", "169.254.169.254", "10.0.0.1:53"} {
		connected, _, _, err := QueryDNS("A", "example.org.", server, config)
		if connected {
			t.Errorf("expected DNS query to %s to be refused", server)
		}
		expectNetworkPolicyError(t, err)
	}
}

func TestNetworkPolicy_ICMP(t *testing.T) {
	for _, target := range []string{"127.0.0.1", "169.254.169.254", "localhost"} {
		if connected, _ := Ping(target, newPolicyConfig(t, NetworkPolicyAllowPrivate)); connected {
			t.Errorf("expected ping to %s to be refused", target)
		}
	}
	if connected, _ := Ping("10.0.0.1", newPolicyConfig(t, NetworkPolicyPublicOnly)); connected {
		t.Error("expected ping to a private address to be refused")
	}
}

func TestNetworkPolicy_SCTP(t *testing.T) {
	if CanCreateSCTPConnection("127.0.0.1:1234", newPolicyConfig(t, NetworkPolicyPublicOnly)) {
		t.Error("expected SCTP connection to loopback to be refused")
	}
}

func TestNetworkPolicy_GRPC(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	connected, _, err, _ := PerformGRPCHealthCheck(listener.Addr().String(), false, newPolicyConfig(t, NetworkPolicyPublicOnly))
	if connected {
		t.Error("expected gRPC connection to be refused")
	}
	expectNetworkPolicyError(t, err)
}

func TestConfig_GetMaxBodySize(t *testing.T) {
	if size := (&Config{}).GetMaxBodySize(); size != DefaultMaxBodySize {
		t.Errorf("expected default of %d, got %d", DefaultMaxBodySize, size)
	}
	if size := GetDefaultConfig().GetMaxBodySize(); size != DefaultMaxBodySize {
		t.Errorf("expected default of %d, got %d", DefaultMaxBodySize, size)
	}
	if size := (&Config{MaxBodySize: 42}).GetMaxBodySize(); size != 42 {
		t.Errorf("expected 42, got %d", size)
	}
}

func TestLimitedWriter(t *testing.T) {
	var buffer bytes.Buffer
	writer := &limitedWriter{w: &buffer, n: 5}
	if n, err := writer.Write([]byte("abc")); n != 3 || err != nil {
		t.Errorf("unexpected write result %d, %v", n, err)
	}
	if n, err := writer.Write([]byte("defgh")); n != 5 || err != nil {
		t.Errorf("expected writes past the limit to be discarded silently, got %d, %v", n, err)
	}
	if n, err := writer.Write([]byte("ijk")); n != 3 || err != nil {
		t.Errorf("expected writes past the limit to be discarded silently, got %d, %v", n, err)
	}
	if buffer.String() != "abcde" {
		t.Errorf("expected abcde, got %s", buffer.String())
	}
}
