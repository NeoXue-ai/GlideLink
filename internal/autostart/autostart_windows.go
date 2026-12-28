//go:build windows

package autostart

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

const (
	hkeyCurrentUser = uintptr(0x80000001)
	keyQueryValue   = 0x0001
	keySetValue     = 0x0002
	regSZ           = 1
	runSubKey       = `Software\Microsoft\Windows\CurrentVersion\Run`
	valueName       = "GlideLink"
)

var (
	advapi32         = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyEx = advapi32.NewProc("RegOpenKeyExW")
	procRegQueryVal  = advapi32.NewProc("RegQueryValueExW")
	procRegSetVal    = advapi32.NewProc("RegSetValueExW")
	procRegDelVal    = advapi32.NewProc("RegDeleteValueW")
	procRegCloseKey  = advapi32.NewProc("RegCloseKey")
)

func IsEnabled() bool {
	sub, _ := syscall.UTF16PtrFromString(runSubKey)
	var hKey uintptr
	r, _, _ := procRegOpenKeyEx.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(sub)), 0, keyQueryValue, uintptr(unsafe.Pointer(&hKey)))
	if r != 0 {
		return false
	}
	defer procRegCloseKey.Call(hKey)

	valName, _ := syscall.UTF16PtrFromString(valueName)
	var dataType uint32
	var dataLen uint32
	r, _, _ = procRegQueryVal.Call(hKey, uintptr(unsafe.Pointer(valName)), 0, uintptr(unsafe.Pointer(&dataType)), 0, uintptr(unsafe.Pointer(&dataLen)))
	return r == 0 && dataLen > 0
}

func SetEnabled(enable bool) error {
	sub, _ := syscall.UTF16PtrFromString(runSubKey)
	var hKey uintptr
	r, _, _ := procRegOpenKeyEx.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(sub)), 0, keySetValue, uintptr(unsafe.Pointer(&hKey)))
	if r != 0 {
		return fmt.Errorf("open registry Run key failed: %d", r)
	}
	defer procRegCloseKey.Call(hKey)

	valName, _ := syscall.UTF16PtrFromString(valueName)
	if !enable {
		procRegDelVal.Call(hKey, uintptr(unsafe.Pointer(valName)))
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, _ = filepath.Abs(exe)
	cmd := fmt.Sprintf(`"%s" --background`, exe)
	utf16Cmd, err := syscall.UTF16FromString(cmd)
	if err != nil {
		return err
	}
	byteLen := uint32(len(utf16Cmd) * 2)
	r, _, _ = procRegSetVal.Call(
		hKey,
		uintptr(unsafe.Pointer(valName)),
		0,
		regSZ,
		uintptr(unsafe.Pointer(&utf16Cmd[0])),
		uintptr(byteLen),
	)
	if r != 0 {
		return fmt.Errorf("set registry Run value failed: %d", r)
	}
	return nil
}
