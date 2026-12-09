//go:build linux

package control

import "os"

func endpointProcessUID() uint32 { return uint32(os.Getuid()) }
