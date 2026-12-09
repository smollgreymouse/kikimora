//go:build !linux

package control

func endpointProcessUID() uint32 { return 0 }
