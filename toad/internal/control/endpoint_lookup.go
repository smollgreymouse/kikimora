package control

import (
	"fmt"
	"net/netip"

	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
)

func socketLookupForEndpoint(address netip.AddrPort, configured []endpoint.EndpointSpec, uid uint32) (endpoint.SocketLookup, error) {
	var selected *endpoint.EndpointSpec
	for i := range configured {
		spec := &configured[i]
		port := spec.Port
		if spec.Address.IsValid() {
			port = uint16(spec.Address.Port())
		}
		if port == 0 || port != uint16(address.Port()) {
			continue
		}
		if selected == nil {
			selected = spec
			continue
		}
		selectedPort := selected.Port
		if selected.Address.IsValid() {
			selectedPort = uint16(selected.Address.Port())
		}
		if selected.Network != spec.Network || selectedPort != port {
			return endpoint.SocketLookup{}, fmt.Errorf("resolved endpoint %s has ambiguous transport selectors", address)
		}
	}
	if selected == nil {
		return endpoint.SocketLookup{}, fmt.Errorf("resolved endpoint %s has no configured transport selector", address)
	}
	return endpoint.SocketLookup{UID: uid, Network: selected.Network, Port: uint16(address.Port())}, nil
}
