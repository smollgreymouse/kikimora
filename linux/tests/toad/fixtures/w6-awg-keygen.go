// SPDX-License-Identifier: GPL-3.0-or-later
//
// w6-awg-keygen creates synthetic client/server identities for the installed
// W6.7 desktop journey. The manifest is test-only material and is written
// atomically without printing any key material to stdout.
package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type key struct {
	PrivateBase64 string `json:"private_key_base64"`
	PublicBase64  string `json:"public_key_base64"`
	PrivateHex    string `json:"private_key_hex"`
	PublicHex     string `json:"public_key_hex"`
}

type peer struct {
	Client       key    `json:"client"`
	Server       key    `json:"server"`
	PresharedB64 string `json:"preshared_key_base64"`
	PresharedHex string `json:"preshared_key_hex"`
}

type manifest struct {
	Schema int  `json:"schema"`
	A      peer `json:"a"`
	B      peer `json:"b"`
}

func main() {
	if len(os.Args) != 2 || !filepath.IsAbs(os.Args[1]) {
		fail("usage: w6-awg-keygen /absolute/path/to/manifest.json")
	}

	info, err := os.Stat(filepath.Dir(os.Args[1]))
	if err != nil {
		fail("inspect fixture directory: %v", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		fail("fixture directory must be a private directory with no group/other access")
	}

	value := manifest{Schema: 1}
	value.A = generatePeer()
	value.B = generatePeer()

	file, err := os.OpenFile(os.Args[1], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fail("create manifest: %v", err)
	}
	if err := writeManifest(file, value); err != nil {
		_ = file.Close()
		_ = os.Remove(os.Args[1])
		fail("write manifest: %v", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(os.Args[1])
		fail("sync manifest: %v", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(os.Args[1])
		fail("close manifest: %v", err)
	}
	if err := os.Chmod(os.Args[1], 0o600); err != nil {
		_ = os.Remove(os.Args[1])
		fail("set manifest mode: %v", err)
	}
	fmt.Fprintln(os.Stdout, "W6.7 synthetic AWG identities generated; manifest mode 0600")
}

func generatePeer() peer {
	var result peer
	result.Client = generateKey()
	result.Server = generateKey()
	preshared := make([]byte, 32)
	if _, err := rand.Read(preshared); err != nil {
		fail("generate preshared key: %v", err)
	}
	result.PresharedB64 = base64.StdEncoding.EncodeToString(preshared)
	result.PresharedHex = hex.EncodeToString(preshared)
	return result
}

func generateKey() key {
	private, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		fail("generate X25519 key: %v", err)
	}
	privateBytes := private.Bytes()
	publicBytes := private.PublicKey().Bytes()
	return key{
		PrivateBase64: base64.StdEncoding.EncodeToString(privateBytes),
		PublicBase64:  base64.StdEncoding.EncodeToString(publicBytes),
		PrivateHex:    hex.EncodeToString(privateBytes),
		PublicHex:     hex.EncodeToString(publicBytes),
	}
}

func writeManifest(dst io.Writer, value manifest) error {
	encoder := json.NewEncoder(dst)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "w6-awg-keygen: "+format+"\n", args...)
	os.Exit(1)
}
