package mdns

import (
	"fmt"
	"net"
	"strings"

	"github.com/grandcat/zeroconf"
)

// ZeroconfRegistrar publie les annonces via grandcat/zeroconf.
type ZeroconfRegistrar struct {
	host  string // nom d'hôte annoncé (sans « .local »)
	iface string // interface imposée ; vide = toutes les interfaces éligibles
}

// NewZeroconfRegistrar crée l'adaptateur ; iface vide = toutes les interfaces
// multicast actives hors loopback et ponts Docker.
func NewZeroconfRegistrar(host, iface string) *ZeroconfRegistrar {
	return &ZeroconfRegistrar{host: host, iface: iface}
}

// excludedPrefixes : interfaces virtuelles Docker, jamais annoncées par défaut.
var excludedPrefixes = []string{"docker", "br-", "veth"}

// interfaces retourne les interfaces à utiliser ; un nom inconnu est une erreur.
func (z *ZeroconfRegistrar) interfaces() ([]net.Interface, error) {
	if z.iface != "" {
		ifi, err := net.InterfaceByName(z.iface)
		if err != nil {
			return nil, fmt.Errorf("interface mDNS %q introuvable : %w", z.iface, err)
		}
		return []net.Interface{*ifi}, nil
	}
	all, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []net.Interface
	for _, ifi := range all {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		excluded := false
		for _, p := range excludedPrefixes {
			if strings.HasPrefix(ifi.Name, p) {
				excluded = true
			}
		}
		if !excluded {
			out = append(out, ifi)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("aucune interface multicast disponible pour mDNS")
	}
	return out, nil
}

// addresses liste les adresses IPv4 et IPv6 globales des interfaces (les
// adresses link-local IPv6 sont ignorées : inutilisables sans zone).
func addresses(ifaces []net.Interface) []string {
	var ips []string
	for _, ifi := range ifaces {
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.IsLinkLocalUnicast() || ipn.IP.IsLoopback() {
				continue
			}
			ips = append(ips, ipn.IP.String())
		}
	}
	return ips
}

// Register annonce le service. RegisterProxy est utilisé (et non Register)
// pour que les enregistrements A/AAAA correspondent au nom d'hôte Printpit
// (PRINTPIT_HOSTNAME) et aux seules interfaces retenues, pas au os.Hostname()
// ni à toutes les adresses de la machine (ponts Docker compris).
func (z *ZeroconfRegistrar) Register(instance, service string, port int, txt []string) (Handle, error) {
	ifaces, err := z.interfaces()
	if err != nil {
		return nil, err
	}
	ips := addresses(ifaces)
	if len(ips) == 0 {
		return nil, fmt.Errorf("aucune adresse IP sur les interfaces mDNS")
	}
	srv, err := zeroconf.RegisterProxy(instance, service, "local.", port, z.host, ips, txt, ifaces)
	if err != nil {
		return nil, err
	}
	return srv, nil
}
