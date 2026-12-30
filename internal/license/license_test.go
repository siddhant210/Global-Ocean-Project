package license

import (
	"crypto/ed25519"
	"testing"
	"time"
)

func TestLicense(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	other, _, _ := ed25519.GenerateKey(nil)
	key, err := Issue(License{"X", "AAAAA0000A", "M1", "2027-03-31"}, priv)
	if err != nil {
		t.Fatal(err)
	}
	last := time.Date(2027, 3, 31, 23, 0, 0, 0, time.Local)
	l, err := CheckWith(pub, key, "m1", last)
	if err != nil || !l.Covers("27AAAAA0000A1Z5") || l.Covers("27BBBBB0000A1Z5") {
		t.Fatal(l, err)
	}
	for name, f := range map[string]func() (License, error){
		"expired":      func() (License, error) { return CheckWith(pub, key, "M1", last.Add(2*time.Hour)) },
		"other pc":     func() (License, error) { return CheckWith(pub, key, "M2", last) },
		"other signer": func() (License, error) { return CheckWith(other, key, "M1", last) },
		"tampered":     func() (License, error) { return CheckWith(pub, "A"+key, "M1", last) },
		"empty":        func() (License, error) { return CheckWith(pub, "", "M1", last) },
	} {
		if _, err := f(); err == nil {
			t.Error(name, "accepted")
		}
	}
}
