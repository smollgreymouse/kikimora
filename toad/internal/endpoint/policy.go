package endpoint

import "net/netip"

type Source string

const (
	SourceNative        Source = "native"
	SourceStatic        Source = "static"
	SourceCommandCompat Source = "command-compat"
	SourceHapp          Source = "happ"
)

type Policy struct {
	Role       string
	Zone       string
	Priority   int
	Source     Source
	StaticFile string
	Command    string
	Routes     []Route
}
type Route struct {
	Prefix  netip.Prefix
	Gateway netip.Addr
	IfIndex int
	Metric  uint32
	Lookup  *SocketLookup
}

// SocketLookup describes the selectors of the transport socket whose first
// packet must follow this endpoint route. Linux uses UID and mark for a real
// kernel lookup; Network and Port let it fail closed when earlier L4 rules
// cannot be represented by the available route-get API.
type SocketLookup struct {
	UID     uint32
	Mark    uint32
	Network string
	Port    uint16
}
type EndpointSpec struct {
	Network  string
	Hostname string
	Address  netip.AddrPort
	Port     uint16
}

func (p Policy) Valid() bool { return p.Role != "" && p.Zone != "" && p.Priority > 0 }
