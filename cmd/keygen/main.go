// keygen issues licences. Keep it and private.key to yourself.
package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gol-tally-connector/internal/license"
)

func main() {
	if err := run(); err != nil {
		fmt.Println("ERROR:", err)
	}
	if len(os.Args) == 1 {
		fmt.Print("\nPress Enter to close.")
		in.ReadString('\n')
	}
}

var in = bufio.NewReader(os.Stdin)

func ask(q string) string {
	fmt.Print(q + ": ")
	s, _ := in.ReadString('\n')
	return strings.TrimSpace(s)
}

func run() error {
	if len(os.Args) == 4 && os.Args[1] == "init" {
		return initKeys(os.Args[2], os.Args[3])
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(exe)
	b, err := os.ReadFile(filepath.Join(dir, "private.key"))
	if err != nil {
		return fmt.Errorf("private.key must be in the same folder as this program: %w", err)
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return fmt.Errorf("private.key is damaged")
	}
	fmt.Println("GOL Tally Connector - licence generator")
	key, err := license.Issue(license.License{
		Customer:  ask("Customer name"),
		PAN:       strings.ToUpper(ask("Customer PAN (10 characters)")),
		Machine:   strings.ToUpper(ask("Machine ID (from the Licence tab)")),
		ExpiresOn: ask("Valid until (yyyy-mm-dd)"),
	}, ed25519.NewKeyFromSeed(seed))
	if err != nil {
		return err
	}
	fmt.Println("\nLicence key:\n\n" + key)
	return nil
}

// initKeys makes a new key pair. Licences issued with the old one stop working
// in connectors built with the new public key, so it refuses to overwrite.
func initKeys(privPath, pubPath string) error {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(privPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := fmt.Fprintln(f, base64.StdEncoding.EncodeToString(priv.Seed())); err != nil {
		return err
	}
	return os.WriteFile(pubPath, []byte(base64.StdEncoding.EncodeToString(pub)+"\n"), 0o644)
}
