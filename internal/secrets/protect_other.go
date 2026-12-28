//go:build !windows

package secrets

// On other operating systems the files package restricts files to mode 0600.
// Use an encrypted home directory or disk if encryption at rest is needed.
func protect(b []byte) ([]byte, error)   { return append([]byte{}, b...), nil }
func unprotect(b []byte) ([]byte, error) { return append([]byte{}, b...), nil }
