package x402

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"syscall"
	"time"
)

// publicTransport is the transport of probes and paid requests. It checks the
// address each connection is really made to, after the host name was
// resolved, and refuses one that is not on the public internet
// (isBlockedIP): a name can point anywhere, and to another place at the next
// lookup. With a proxy (HTTP_PROXY, HTTPS_PROXY) the connection is made to the
// proxy, which resolves the name; the proxy's own address is the user's choice
// and may be private.
func publicTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()

	var proxies sync.Map // "host:port" of every proxy in use
	t.Proxy = func(req *http.Request) (*url.URL, error) {
		proxy, err := http.ProxyFromEnvironment(req)
		if proxy != nil {
			proxies.Store(proxyAddress(proxy), true)
		}
		return proxy, err
	}

	direct := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: refuseLocalAddress}
	toProxy := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if _, ok := proxies.Load(addr); ok {
			return toProxy.DialContext(ctx, network, addr)
		}
		return direct.DialContext(ctx, network, addr)
	}
	return t
}

// proxyAddress is the address net/http dials for a proxy URL.
func proxyAddress(proxy *url.URL) string {
	port := proxy.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443", "socks5": "1080", "socks5h": "1080"}[proxy.Scheme]
	}
	return net.JoinHostPort(proxy.Hostname(), port)
}

// refuseLocalAddress is a net.Dialer Control function: address holds the IP
// address about to be connected to.
func refuseLocalAddress(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || isBlockedIP(ip) {
		return fmt.Errorf("the host name points to %s, a private/internal IP address, which is not allowed", host)
	}
	return nil
}
