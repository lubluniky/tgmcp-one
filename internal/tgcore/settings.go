package tgcore

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	goruntime "runtime"
	"strconv"

	"golang.org/x/net/proxy"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
)

// testDCID is the data center used on the Telegram test servers.
const testDCID = 2

// netConfig is a snapshot of the settings a client is built with.
type netConfig struct {
	apiID   int
	apiHash string
	proxy   string
	testDC  bool
}

// proxySpec is a parsed proxy setting.
type proxySpec struct {
	// addr is host:port of the SOCKS5 server.
	addr string
	// auth is nil without credentials.
	auth *proxy.Auth
}

// parseProxy parses the proxy setting: "socks5://[user:pass@]host:port".
// "socks5h" is accepted as a synonym: host names of Telegram servers are IP
// addresses anyway. It returns nil for an empty setting.
func parseProxy(raw string) (*proxySpec, error) {
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		// url.Parse errors quote the input, which may contain the password.
		return nil, errors.New("proxy must look like socks5://[user:pass@]host:port")
	}
	if u.Scheme != "socks5" && u.Scheme != "socks5h" {
		return nil, fmt.Errorf("proxy scheme %q is not supported, use socks5://[user:pass@]host:port", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("proxy host is missing, use socks5://[user:pass@]host:port")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("proxy port is missing or invalid, use socks5://[user:pass@]host:port")
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("proxy must not have a path or query, use socks5://[user:pass@]host:port")
	}
	spec := &proxySpec{addr: net.JoinHostPort(u.Hostname(), u.Port())}
	if u.User != nil {
		password, _ := u.User.Password()
		spec.auth = &proxy.Auth{User: u.User.Username(), Password: password}
	}
	return spec, nil
}

// dialFunc returns the dial function that connects through the proxy.
func (p *proxySpec) dialFunc() (dcs.DialFunc, error) {
	dialer, err := proxy.SOCKS5("tcp", p.addr, p.auth, proxy.Direct)
	if err != nil {
		return nil, fmt.Errorf("configure proxy: %w", err)
	}
	ctxDialer, ok := dialer.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("configure proxy: dialer does not support contexts")
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return ctxDialer.DialContext(ctx, network, addr)
	}, nil
}

// transport describes how clients reach Telegram.
type transport struct {
	list     dcs.List
	dc       int
	resolver dcs.Resolver
	keys     []telegram.PublicKey
}

// buildTransport returns the DC list and the resolver for the settings.
func buildTransport(cfg netConfig) (transport, error) {
	t := transport{list: dcs.Prod()}
	if cfg.testDC {
		t.list, t.dc = dcs.Test(), testDCID
	}
	spec, err := parseProxy(cfg.proxy)
	if err != nil {
		return transport{}, err
	}
	if spec != nil {
		dial, err := spec.dialFunc()
		if err != nil {
			return transport{}, err
		}
		t.resolver = dcs.Plain(dcs.PlainOptions{Dial: dial})
	}
	return t, nil
}

// deviceConfig is what Telegram shows in the list of active sessions. It
// deliberately carries nothing about the host: no host name, user name or
// exact OS version.
func deviceConfig(version string) telegram.DeviceConfig {
	if version == "" {
		version = "dev"
	}
	return telegram.DeviceConfig{
		DeviceModel:    "tgmcp",
		SystemVersion:  systemName(goruntime.GOOS),
		AppVersion:     version,
		SystemLangCode: "en",
		LangCode:       "en",
	}
}

func systemName(goos string) string {
	switch goos {
	case "darwin":
		return "macOS"
	case "linux":
		return "Linux"
	case "windows":
		return "Windows"
	case "freebsd":
		return "FreeBSD"
	}
	return "Unknown"
}
