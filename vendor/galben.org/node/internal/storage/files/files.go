// Package files publishes and reads the small files that hold keys, seeds and
// wallets. A reader never finds a partial file, and private data is only read
// from files that nobody else can access.
package files

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

var (
	// ErrPrivate reports a file that is not regular, that other users can
	// access or that was replaced while it was being opened.
	ErrPrivate = errors.New("expected a private regular file")

	// ErrSize reports a file outside the accepted sizes.
	ErrSize = errors.New("unexpected file size")
)

// Publish writes a complete private file and makes it visible under path in one
// step. The prefix names the temporary file, which stays in the same directory
// after a crash. With replace it overwrites the destination. Otherwise an
// existing file is kept and the error matches fs.ErrExist.
//
// The result reports whether path already holds the new data. If it comes with
// an error, a power failure could still undo the publication.
func Publish(path, prefix string, data []byte, replace bool) (published bool, err error) {
	// A link fails if the destination exists. A rename replaces it atomically.
	place := os.Link
	if replace {
		place = os.Rename
	}
	return publish(path, prefix, data, place, SyncDir)
}

// publish receives its last system calls so that tests can simulate failures.
func publish(path, prefix string, data []byte, place func(string, string) error, syncDir func(string) error) (bool, error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, prefix+"*")
	if err != nil {
		return false, err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = place(f.Name(), path)
	}
	// The temporary name no longer exists after a rename.
	cleanup := os.Remove(f.Name())
	if errors.Is(cleanup, fs.ErrNotExist) {
		cleanup = nil
	}
	if err != nil {
		return false, errors.Join(err, cleanup)
	}
	return true, errors.Join(cleanup, syncDir(dir))
}

// SyncDir persists the entries of a directory. It is a no-op on Windows, which
// cannot synchronize directories.
func SyncDir(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// private reports whether a file is regular and only its owner can access it.
// Windows has no permission bits, so there it only checks the type.
func private(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0)
}

// StatPrivate describes a private file without opening it. It does not follow
// links, so a link in place of the file returns ErrPrivate.
func StatPrivate(path string) (fs.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !private(info) {
		return nil, ErrPrivate
	}
	return info, nil
}

// ReadPrivate reads a complete private file of minimum to maximum bytes. It
// also returns the identity of the file that it read. The caller must clear the
// data, and keep the containing directory under its control.
func ReadPrivate(path string, minimum, maximum int) ([]byte, fs.FileInfo, error) {
	info, err := StatPrivate(path)
	if err != nil {
		return nil, nil, err
	}
	if info.Size() < int64(minimum) || info.Size() > int64(maximum) {
		return nil, nil, ErrSize
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	// The path or the permissions could have changed after the first check.
	opened, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !os.SameFile(info, opened) || !private(opened) {
		return nil, nil, ErrPrivate
	}
	// The extra byte detects a file that has grown.
	data := make([]byte, maximum+1)
	n, err := io.ReadFull(f, data)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = nil
	}
	if err == nil && (n < minimum || n > maximum) {
		err = ErrSize
	}
	if err != nil {
		clear(data)
		return nil, nil, err
	}
	return data[:n], opened, nil
}
