// sign signs a release's SHA256SUMS.txt with RenderRanch's release key.
//
//	sign -keygen                        print a new key pair: public key (hex) on
//	                                    stdout, private seed (hex) on stderr, for
//	                                    the vault only
//	sign vX.Y.Z SHA256SUMS.txt < seed   write SHA256SUMS.txt.sig over
//	                                    "RenderRanch vX.Y.Z\n" + the file (the seed
//	                                    comes on stdin, never on the command line)
//
// The app embeds the public key (update.go) and refuses an update, or a
// Flamenco Manager build, whose checksum list is not signed by it for that tag.
package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "-keygen" {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			panic(err)
		}
		fmt.Println(hex.EncodeToString(pub))
		fmt.Fprintln(os.Stderr, hex.EncodeToString(priv.Seed()))
		return
	}
	if len(os.Args) != 3 || !strings.HasPrefix(os.Args[1], "v") {
		fmt.Fprintln(os.Stderr, "usage: sign -keygen | sign vX.Y.Z SHA256SUMS.txt < seed")
		os.Exit(2)
	}
	tag, file := os.Args[1], os.Args[2]
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	// Windows PowerShell may add a byte order mark: keep only hex digits.
	seed, err := hex.DecodeString(strings.Map(func(r rune) rune {
		if strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return r
		}
		return -1 // drops a byte order mark, spaces and line ends
	}, line))
	if err != nil || len(seed) != ed25519.SeedSize {
		fmt.Fprintln(os.Stderr, "bad seed on stdin")
		os.Exit(1)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		panic(err)
	}
	msg := append([]byte("RenderRanch "+tag+"\n"), data...)
	sig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), msg)
	if err := os.WriteFile(file+".sig", []byte(base64.StdEncoding.EncodeToString(sig)+"\n"), 0o644); err != nil {
		panic(err)
	}
	fmt.Println("signed", file, "for", tag)
}
