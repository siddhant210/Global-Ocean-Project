//go:build !windows

package license

import "os"

func rawMachineID() (string, error) {
	b, err := os.ReadFile("/etc/machine-id")
	if err != nil || len(b) == 0 {
		return os.Hostname()
	}
	return string(b), nil
}
