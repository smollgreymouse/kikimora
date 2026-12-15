// Command fixture-interfaces owns the native interfaces used by desktop Layer C.
// It reports their names once configured and releases them when stdin closes.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"

	"github.com/smollgreymouse/kikimora/toad/internal/platform"
)

func run() error {
	if len(os.Args) != 3 {
		return fmt.Errorf("usage: fixture-interfaces <alpha-name> <beta-name>")
	}
	names := os.Args[1:]
	if names[0] == names[1] {
		return fmt.Errorf("interface names must be distinct")
	}
	for _, name := range names {
		if _, err := net.InterfaceByName(name); err == nil {
			return fmt.Errorf("interface %q already exists", name)
		}
	}
	var actual []string
	for i, name := range names {
		tunnel, err := platform.CreateTunnel(platform.TunnelSpec{
			Name: name, MTU: 1380,
			Addresses: []netip.Prefix{netip.MustParsePrefix([]string{"10.0.0.2/32", "10.0.0.3/32"}[i])},
		})
		if err != nil {
			return err
		}
		defer tunnel.Close()
		actual = append(actual, tunnel.Name())
	}
	if err := json.NewEncoder(os.Stdout).Encode(actual); err != nil {
		return err
	}
	_, err := io.Copy(io.Discard, os.Stdin)
	return err
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
