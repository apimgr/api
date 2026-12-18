//go:build !windows

// Package update - Unix binary replacement. Unix allows renaming over a
// running executable: the old binary stays mapped in memory until the
// process exits, and the new one takes over on next start.
package update

import (
	"fmt"
	"os"
	"syscall"
)

func openStagedFile(path string, expectedUID int) (*os.File, error) {
	if expectedUID < 0 {
		return nil, fmt.Errorf("staged update owner is invalid")
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || int(stat.Uid) != expectedUID {
		_ = file.Close()
		return nil, fmt.Errorf("staged update file has an unexpected type or owner")
	}
	return file, nil
}

// replaceBinary replaces the running binary at currentPath with the
// downloaded, checksum-verified binary at newBinaryPath.
func replaceBinary(currentPath, newBinaryPath string) error {
	info, err := os.Stat(currentPath)
	if err != nil {
		return fmt.Errorf("failed to stat current binary: %w", err)
	}

	if err := os.Chmod(newBinaryPath, info.Mode()); err != nil {
		return fmt.Errorf("failed to set replacement permissions: %w", err)
	}
	// Atomic rename: new binary replaces current after its mode is prepared.
	if err := os.Rename(newBinaryPath, currentPath); err != nil {
		return fmt.Errorf("failed to replace binary: %w", err)
	}

	return nil
}

// Restart re-executes the current process in place (Unix), replacing the
// running process image so the newly installed binary takes over
// immediately.
func Restart() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}

	return syscall.Exec(exe, os.Args, os.Environ())
}
