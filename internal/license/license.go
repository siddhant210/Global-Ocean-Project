// Package license issues and checks signed licences. Only the holder of the
// private key can issue one; the connector carries just the public key.
package license

import (
	"crypto/ed25519"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

//go:embed public.key
var publicKey string

type License struct {
	Customer  string `json:"customer"`
	PAN       string `json:"pan"`     // covers every GSTIN (branch) under this PAN
	Machine   string `json:"machine"` // machine ID shown on the Licence tab
	ExpiresOn string `json:"expires"` // yyyy-mm-dd, last valid day
}

var enc = base64.RawURLEncoding

func Issue(l License, private ed25519.PrivateKey) (string, error) {
	if l.Customer == "" || len(l.PAN) != 10 || l.Machine == "" {
		return "", errors.New("customer, a 10-character PAN and the machine ID are required")
	}
	if _, err := time.Parse("2006-01-02", l.ExpiresOn); err != nil {
		return "", errors.New("expiry must be yyyy-mm-dd")
	}
	body, err := json.Marshal(l)
	if err != nil {
		return "", err
	}
	return enc.EncodeToString(body) + "." + enc.EncodeToString(ed25519.Sign(private, body)), nil
}

// Check verifies a key against the embedded public key.
func Check(key, machine string, now time.Time) (License, error) {
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(publicKey))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return License{}, errors.New("this build has no valid public key")
	}
	return CheckWith(pub, key, machine, now)
}

func CheckWith(pub ed25519.PublicKey, key, machine string, now time.Time) (License, error) {
	var l License
	key = strings.Join(strings.Fields(key), "")
	if key == "" {
		return l, errors.New("no licence installed")
	}
	a, b, ok := strings.Cut(key, ".")
	body, err1 := enc.DecodeString(a)
	sig, err2 := enc.DecodeString(b)
	if !ok || err1 != nil || err2 != nil || !ed25519.Verify(pub, body, sig) {
		return l, errors.New("licence key is not valid")
	}
	if err := json.Unmarshal(body, &l); err != nil {
		return l, errors.New("licence key is not valid")
	}
	if !strings.EqualFold(l.Machine, machine) {
		return l, errors.New("licence is for a different computer")
	}
	end, err := time.ParseInLocation("2006-01-02", l.ExpiresOn, now.Location())
	if err != nil || !now.Before(end.AddDate(0, 0, 1)) {
		return l, fmt.Errorf("licence expired on %s", l.ExpiresOn)
	}
	return l, nil
}

// Covers reports whether a GSTIN belongs to the licensed PAN.
func (l License) Covers(gstin string) bool {
	return len(gstin) == 15 && strings.EqualFold(gstin[2:12], l.PAN)
}
