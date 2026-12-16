//go:build darwin

package daemon

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
)

func networkChangeSignals(ctx context.Context) <-chan struct{} {
	return watchNetworkChanges(ctx, localNetworkSnapshot, networkSampleInterval, networkStableFor, networkChangeCooldown)
}

// localNetworkSnapshot records interface state and usable address families,
// not traffic to Telegram or another network endpoint.
func localNetworkSnapshot() (string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	sort.Slice(interfaces, func(i, j int) bool { return interfaces[i].Name < interfaces[j].Name })
	var snapshot strings.Builder
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			return "", err
		}
		var addresses []string
		if iface.Flags&net.FlagUp != 0 {
			for _, addr := range addrs {
				ip := interfaceIP(addr)
				if ip != nil && ip.IsGlobalUnicast() {
					addresses = append(addresses, ip.String())
				}
			}
		}
		sort.Strings(addresses)
		_, _ = fmt.Fprintf(&snapshot, "%q:%t", iface.Name, iface.Flags&net.FlagUp != 0)
		for _, addr := range addresses {
			_, _ = fmt.Fprintf(&snapshot, ":%q", addr)
		}
		snapshot.WriteByte(';')
	}
	return snapshot.String(), nil
}

func interfaceIP(addr net.Addr) net.IP {
	switch a := addr.(type) {
	case *net.IPNet:
		return a.IP
	case *net.IPAddr:
		return a.IP
	default:
		return nil
	}
}
