package streamer

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/krpc"
	"github.com/anacrolix/torrent"
)

const maxCachedDHTNodes = 64

type dhtNodeProvider interface {
	Nodes() []krpc.NodeInfo
}

// loadCachedDHTAddrs reads previously observed good IPv4 DHT node addresses
// from path. Missing or corrupt files simply return nil so bootstrap falls
// back cleanly to global bootstrap servers.
func loadCachedDHTAddrs(path string) []dht.Addr {
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var addrs []string
	if err := json.Unmarshal(raw, &addrs); err != nil {
		return nil
	}

	seen := make(map[string]struct{}, len(addrs))
	out := make([]dht.Addr, 0, min(len(addrs), maxCachedDHTNodes))
	for _, s := range addrs {
		if len(out) >= maxCachedDHTNodes {
			break
		}
		if _, dup := seen[s]; dup {
			continue
		}
		udpAddr, err := net.ResolveUDPAddr("udp4", s)
		if err != nil || udpAddr.IP == nil || udpAddr.Port <= 0 {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, dht.NewAddr(udpAddr))
	}
	return out
}

// saveCachedDHTNodes persists up to maxCachedDHTNodes non-bad IPv4 DHT nodes
// from the client's routing tables so subsequent launches bootstrap in <1s.
func saveCachedDHTNodes(path string, servers []torrent.DhtServer) error {
	if path == "" || len(servers) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, maxCachedDHTNodes)
	addrs := make([]string, 0, maxCachedDHTNodes)

	for _, srv := range servers {
		provider, ok := srv.(dhtNodeProvider)
		if !ok {
			continue
		}
		for _, ni := range provider.Nodes() {
			if len(addrs) >= maxCachedDHTNodes {
				break
			}
			ip := ni.Addr.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ni.Addr.Port <= 0 {
				continue
			}
			s := (&net.UDPAddr{IP: ip, Port: ni.Addr.Port}).String()
			if _, dup := seen[s]; dup {
				continue
			}
			seen[s] = struct{}{}
			addrs = append(addrs, s)
		}
	}
	if len(addrs) == 0 {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(addrs)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func makeDHTStartingNodes(cachePath string) func(network string) dht.StartingNodesGetter {
	return func(network string) dht.StartingNodesGetter {
		return func() ([]dht.Addr, error) {
			cached := loadCachedDHTAddrs(cachePath)
			global, err := dht.GlobalBootstrapAddrs(network)
			if len(cached) == 0 {
				return global, err
			}
			return append(cached, global...), nil
		}
	}
}
