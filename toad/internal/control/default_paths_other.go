//go:build !linux && !windows

package control

// 09G-W3.1: non-product fallback (Darwin test builds only) mirrors the Linux
// layout so hermetic tests never depend on the host filesystem shape.

func defaultRoleStateRoot() string {
	return "/var/lib/kikimora/toads"
}

func defaultSecretsDir() string {
	return "/etc/kikimora/secrets"
}
