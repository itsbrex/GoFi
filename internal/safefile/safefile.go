// Package safefile keeps a file's final name from ever holding partial content.
//
// A download is written to a hidden temporary file beside its destination and
// renamed into place only when it is complete. A crash, a kill or a power loss
// therefore leaves the final name either absent or holding the previous
// complete file, never a short or still-encrypted one.
package safefile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"
	"unicode/utf8"
)

const (
	randomHexLength = 12
	maxNameBytes    = 255
)

// ownPart matches this package's temporary names: ".<name>.<12 hex>.part".
var ownPart = regexp.MustCompile(`^\..+\.[0-9a-f]{12}\.part$`)

// Pending is a file being written beside its final destination.
type Pending struct {
	file     *os.File
	final    string
	finished bool
}

// Create opens a temporary file in the destination's folder. Nothing appears
// at final until Commit succeeds.
func Create(final string) (*Pending, error) {
	return create(final, 0o644)
}

func create(final string, mode os.FileMode) (*Pending, error) {
	random := make([]byte, randomHexLength/2)
	if _, err := rand.Read(random); err != nil {
		return nil, fmt.Errorf("create temporary name: %w", err)
	}
	suffix := "." + hex.EncodeToString(random) + ".part"
	base := filepath.Base(final)
	// Keep the temporary name inside the file system's name limit even when
	// the final name is already close to it.
	for len(base) > 0 && 1+len(base)+len(suffix) > maxNameBytes {
		_, size := utf8.DecodeLastRuneInString(base)
		base = base[:len(base)-size]
	}
	file, err := os.OpenFile(filepath.Join(filepath.Dir(final), "."+base+suffix), os.O_RDWR|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return nil, fmt.Errorf("create temporary file: %w", err)
	}
	return &Pending{file: file, final: final}, nil
}

// File returns the temporary file for streaming writes.
func (p *Pending) File() *os.File { return p.file }

// Name returns the path of the temporary file.
func (p *Pending) Name() string { return p.file.Name() }

// Replace swaps the whole temporary content for data.
func (p *Pending) Replace(data []byte) error {
	if err := p.file.Truncate(0); err != nil {
		return err
	}
	if _, err := p.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_, err := p.file.Write(data)
	return err
}

// Commit flushes the temporary file to disk and renames it to the final name.
func (p *Pending) Commit() error {
	if p.finished {
		return errors.New("safefile: write already finished")
	}
	p.finished = true
	name := p.file.Name()
	err := p.file.Sync()
	if closeErr := p.file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, p.final)
	}
	if err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("save %s: %w", filepath.Base(p.final), err)
	}
	syncDir(filepath.Dir(p.final))
	return nil
}

// Discard removes the temporary file. It does nothing after Commit and is safe
// to call more than once, so it can be deferred.
func (p *Pending) Discard() {
	if p.finished {
		return
	}
	p.finished = true
	_ = p.file.Close()
	_ = os.Remove(p.file.Name())
}

// WriteFile writes data to path so that path only ever holds complete content.
func WriteFile(path string, data []byte) error {
	return writeFile(path, data, 0o644)
}

// WritePrivateFile is WriteFile for content that holds a credential: the file
// is readable and writable by its owner only, also when it replaces a file
// that others could read.
func WritePrivateFile(path string, data []byte) error {
	return writeFile(path, data, 0o600)
}

func writeFile(path string, data []byte, mode os.FileMode) error {
	pending, err := create(path, mode)
	if err != nil {
		return err
	}
	defer pending.Discard()
	if err := pending.Replace(data); err != nil {
		return fmt.Errorf("save %s: %w", filepath.Base(path), err)
	}
	return pending.Commit()
}

// syncDir makes a rename durable. It is best effort: some systems cannot sync
// a directory, and the file content itself is already on disk.
func syncDir(dir string) {
	handle, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = handle.Sync()
	_ = handle.Close()
}

// SweepStale removes temporary files this package left in dir, for example
// after a hard kill, once they are older than maxAge. It reports how many it
// removed. A missing folder is not an error.
func SweepStale(dir string, maxAge time.Duration) (int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	removed := 0
	var firstErr error
	cutoff := time.Now().Add(-maxAge)
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !ownPart.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			if firstErr == nil && !errors.Is(err, fs.ErrNotExist) {
				firstErr = err
			}
			continue
		}
		removed++
	}
	return removed, firstErr
}

// State describes what already sits at a destination path.
type State int

const (
	// Absent: nothing is there.
	Absent State = iota
	// Complete: a file with content, or a link that leads to one.
	Complete
	// Empty: a zero-byte regular file. It holds nothing and may be replaced.
	Empty
	// Broken: a link that leads nowhere or to an empty file, or something
	// that is not a file. It must be left untouched and reported.
	Broken
)

// Inspect reports what sits at path without changing it.
func Inspect(path string) (State, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Absent, nil
	}
	if err != nil {
		return Absent, err
	}
	if info.Mode().IsRegular() {
		if info.Size() == 0 {
			return Empty, nil
		}
		return Complete, nil
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		target, err := os.Stat(path)
		if err == nil && target.Mode().IsRegular() && target.Size() > 0 {
			return Complete, nil
		}
	}
	return Broken, nil
}

// BrokenError reports an existing destination that cannot be used and must
// not be overwritten.
type BrokenError struct {
	Path string
}

func (e *BrokenError) Error() string {
	return "existing file is broken (a link that leads nowhere, or not a readable file): " + e.Path
}
