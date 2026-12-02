//go:build linux

package umi

import (
	"os"
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

// scanDirectory keeps a directory descriptor open so metadata lookups can be
// relative to that directory instead of resolving a full path for every entry.
type scanDirectory interface {
	entries() []os.DirEntry
	entrySize(os.DirEntry) (int64, error)
	entryModTime(os.DirEntry) (int64, error)
	openEntry(os.DirEntry) (*os.File, error)
	modTime() (int64, error)
	close()
}

type linuxScanDirectory struct {
	file        *os.File
	fd          int
	entriesList []os.DirEntry
}

func openScanDirectory(path string, cached []os.DirEntry) (scanDirectory, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	entries := cached
	if entries == nil {
		entries, err = f.ReadDir(-1)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		// Signature and Stats use only count/sum/min/max aggregates. Directory
		// entry order cannot affect their results, so avoid sorting this listing.

	}

	return &linuxScanDirectory{file: f, fd: int(f.Fd()), entriesList: entries}, nil
}

func (d *linuxScanDirectory) entries() []os.DirEntry {
	return d.entriesList
}

func (d *linuxScanDirectory) stat(entry os.DirEntry) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Fstatat(d.fd, entry.Name(), &st, unix.AT_SYMLINK_NOFOLLOW)
	return st, err
}

func (d *linuxScanDirectory) entrySize(entry os.DirEntry) (int64, error) {
	st, err := d.stat(entry)
	if err != nil {
		return 0, err
	}
	return st.Size, nil
}

func (d *linuxScanDirectory) entryModTime(entry os.DirEntry) (int64, error) {
	st, err := d.stat(entry)
	if err != nil {
		return 0, err
	}
	return time.Unix(int64(st.Mtim.Sec), int64(st.Mtim.Nsec)).UnixNano(), nil
}

func (d *linuxScanDirectory) openEntry(entry os.DirEntry) (*os.File, error) {
	fd, err := unix.Openat(d.fd, entry.Name(), unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), entry.Name()), nil
}

func (d *linuxScanDirectory) modTime() (int64, error) {
	info, err := d.file.Stat()
	if err != nil {
		return 0, err
	}
	return info.ModTime().UnixNano(), nil
}

func (d *linuxScanDirectory) close() {
	_ = d.file.Close()
}

// openScanFile 打开扫描期只读文件。
func openScanFile(path string) (*os.File, error) {
	return os.Open(path)
}

// scanWorkerCount 返回 Linux 平台扫描阶段建议的并发 worker 数。
func scanWorkerCount(_ []string) int {
	workers := runtime.NumCPU() * 4
	if workers < 4 {
		return 4
	}
	if workers > 32 {
		return 32
	}
	return workers
}
