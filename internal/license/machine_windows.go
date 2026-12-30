package license

import (
	"errors"
	"syscall"
	"unsafe"
)

func rawMachineID() (string, error) {
	const wow64_64Key = 0x0100
	path, _ := syscall.UTF16PtrFromString(`SOFTWARE\Microsoft\Cryptography`)
	name, _ := syscall.UTF16PtrFromString("MachineGuid")
	var k syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, path, 0, syscall.KEY_READ|wow64_64Key, &k); err != nil {
		return "", err
	}
	defer syscall.RegCloseKey(k)
	var buf [128]uint16
	size := uint32(len(buf) * 2)
	var typ uint32
	if err := syscall.RegQueryValueEx(k, name, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &size); err != nil {
		return "", err
	}
	s := syscall.UTF16ToString(buf[:])
	if typ != syscall.REG_SZ || s == "" {
		return "", errors.New("MachineGuid not found")
	}
	return s, nil
}
