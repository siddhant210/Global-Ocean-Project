package license

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// MachineID is a short, stable ID for this computer. The raw ID is not exposed.
func MachineID() (string, error) {
	raw, err := rawMachineID()
	if err != nil {
		return "", err
	}
	h := sha256.Sum256([]byte("gol-tally-connector:" + strings.ToLower(strings.TrimSpace(raw))))
	s := strings.ToUpper(hex.EncodeToString(h[:8]))
	return s[:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:], nil
}
