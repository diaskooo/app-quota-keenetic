package enforce

import (
	"fmt"
	"net/netip"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

// ProxyName is the reverse proxy of the router's web server that publishes the page on KeenDNS:
// https://appquota.<KeenDNS name>.
const ProxyName = "appquota"

// WebProxy is the proxy that publishes the page served on listen (config "listen", 127.0.0.1:<port>) on
// KeenDNS: reachable from the internet over HTTPS, without the router's own login window (the page has its
// own sign-in form, see internal/web).
func WebProxy(listen string) (*router.Proxy, error) {
	ap, err := netip.ParseAddrPort(listen)
	if err != nil {
		return nil, fmt.Errorf("адрес веб-интерфейса %q: %w", listen, err)
	}
	return &router.Proxy{Proto: "http", Host: ap.Addr().String(), Port: int(ap.Port()), NDNS: true, Security: "public"}, nil
}

// NTCECommands are the commands that switch the traffic classifier and its statistics collector on, as far as
// h says they are off, with a configuration save; none when both are on.
func NTCECommands(h router.NTCEHealth) []string {
	var cmds []string
	if !h.ServiceEnabled {
		cmds = append(cmds, "service ntce")
	}
	if !h.StatsEnabled {
		cmds = append(cmds, "no ntce stats disable")
	}
	if len(cmds) > 0 {
		cmds = append(cmds, "system configuration save")
	}
	return cmds
}
