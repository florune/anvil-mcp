//go:build !windows

package fsutil

import "errors"

// TrashSupported reports whether MoveToTrash can use a trash can.
func TrashSupported() bool { return false }

// MoveToTrash is not implemented outside Windows.
func MoveToTrash(string) error {
	return errors.New("moving to the trash is only supported on Windows; pass permanent: true to delete")
}
