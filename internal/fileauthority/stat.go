package fileauthority

import "os"

// Lstat is os.Lstat with the file's identity read now. On Windows os.Lstat
// leaves it to the first os.SameFile, which would read it from whatever is
// at the path by then.
func Lstat(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	// os.SameFile reads the identity and reports false when it cannot.
	if !os.SameFile(info, info) {
		return nil, ErrUntrustedPath
	}
	return info, nil
}
