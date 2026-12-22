// Command jarvis-release is the release maker's tool (not shipped to hosts): it makes the signing key
// and signs a release's SHA256SUMS, so hosts can check an update really comes from the owner.
//
//	jarvis-release keygen <private-key-file>      writes the private key (mode 0600), prints the public key
//	jarvis-release sign <private-key-file> <SHA256SUMS>      writes <SHA256SUMS>.sig
//	jarvis-release verify <public-key-base64> <SHA256SUMS>   checks <SHA256SUMS>.sig
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	fail := func(err error) int { fmt.Fprintln(os.Stderr, "jarvis-release:", err); return 1 }
	switch {
	case len(args) == 2 && args[0] == "keygen":
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return fail(err)
		}
		if _, err := os.Stat(args[1]); err == nil {
			return fail(fmt.Errorf("%s exists: refusing to overwrite a signing key", args[1]))
		}
		if err := os.WriteFile(args[1], []byte(base64.StdEncoding.EncodeToString(priv)+"\n"), 0o600); err != nil {
			return fail(err)
		}
		fmt.Println(base64.StdEncoding.EncodeToString(pub))
	case len(args) == 3 && args[0] == "sign":
		raw, err := os.ReadFile(args[1])
		if err != nil {
			return fail(err)
		}
		priv, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil || len(priv) != ed25519.PrivateKeySize {
			return fail(fmt.Errorf("not a signing key"))
		}
		sums, err := os.ReadFile(args[2])
		if err != nil {
			return fail(err)
		}
		sig := ed25519.Sign(ed25519.PrivateKey(priv), sums)
		if err := os.WriteFile(args[2]+".sig", []byte(base64.StdEncoding.EncodeToString(sig)+"\n"), 0o644); err != nil {
			return fail(err)
		}
		fmt.Println("signed", args[2])
	case len(args) == 3 && args[0] == "verify":
		pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(args[1]))
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return fail(fmt.Errorf("not a public key"))
		}
		sums, err := os.ReadFile(args[2])
		if err != nil {
			return fail(err)
		}
		rawSig, err := os.ReadFile(args[2] + ".sig")
		if err != nil {
			return fail(err)
		}
		sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(rawSig)))
		if err != nil || !ed25519.Verify(ed25519.PublicKey(pub), sums, sig) {
			return fail(fmt.Errorf("BAD SIGNATURE"))
		}
		fmt.Println("signature ok")
	default:
		fmt.Fprintln(os.Stderr, "usage: jarvis-release keygen <key-file> | sign <key-file> <SHA256SUMS> | verify <public-key> <SHA256SUMS>")
		return 2
	}
	return 0
}
