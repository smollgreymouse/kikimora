//go:build linux

package control

// 09G-W3.1: the platform-exact defaults of the live role lifecycle roots.
// They live in platform-specific build files on purpose — shared logic must
// never embed Unix paths.

// defaultRoleStateRoot is the mutable per-role state root created by the
// packaged service through StateDirectory=kikimora/toads.
func defaultRoleStateRoot() string {
	return "/var/lib/kikimora/toads"
}

// defaultSecretsDir is the core-owned per-role secret directory.
func defaultSecretsDir() string {
	return "/etc/kikimora/secrets"
}
