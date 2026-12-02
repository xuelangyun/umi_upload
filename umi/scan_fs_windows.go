//go:build windows

package umi

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	findExInfoBasic       = 1
	findExSearchNameMatch = 0
	findFirstExLargeFetch = 2
)

var (
	scanKernel32DLL     = windows.NewLazySystemDLL("kernel32.dll")
	procFindFirstFileEx = scanKernel32DLL.NewProc("FindFirstFileExW")
)

// scanDirectory 抽象目录列表读取与元数据查询，Windows 下直接复用 FindFirstFileExW 批量返回的元信息。
type scanDirectory interface {
	entries() []os.DirEntry
	entrySize(os.DirEntry) (int64, error)
	entryModTime(os.DirEntry) (int64, error)
	openEntry(os.DirEntry) (*os.File, error)
	modTime() (int64, error)
	close()
}

type winScanDirectory struct {
	path        string
	entriesList []os.DirEntry
}

type winScanDirEntry struct {
	name       string
	size       int64
	modTime    int64
	attrs      uint32
	reparseTag uint32
}

type winScanFileInfo struct {
	entry *winScanDirEntry
}

func (e *winScanDirEntry) Name() string {
	return e.name
}

func (e *winScanDirEntry) isSymlink() bool {
	return e.attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 &&
		(e.reparseTag == windows.IO_REPARSE_TAG_SYMLINK || e.reparseTag == windows.IO_REPARSE_TAG_MOUNT_POINT)
}

func (e *winScanDirEntry) IsDir() bool {
	return !e.isSymlink() && e.attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0
}

func (e *winScanDirEntry) Type() fs.FileMode {
	if e.isSymlink() {
		return fs.ModeSymlink
	}
	if e.attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fs.ModeDir
	}
	return 0
}

func (e *winScanDirEntry) Info() (fs.FileInfo, error) {
	return &winScanFileInfo{entry: e}, nil
}

func (fi *winScanFileInfo) Name() string { return fi.entry.name }
func (fi *winScanFileInfo) Size() int64  { return fi.entry.size }
func (fi *winScanFileInfo) Mode() fs.FileMode {
	mode := fs.FileMode(0o444)
	if fi.entry.attrs&windows.FILE_ATTRIBUTE_READONLY == 0 {
		mode |= 0o222
	}
	if fi.entry.isSymlink() {
		return mode | fs.ModeSymlink
	}
	if fi.entry.attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return mode | fs.ModeDir | 0o111
	}
	return mode
}
func (fi *winScanFileInfo) ModTime() time.Time { return time.Unix(0, fi.entry.modTime) }
func (fi *winScanFileInfo) IsDir() bool        { return fi.entry.IsDir() }
func (fi *winScanFileInfo) Sys() any           { return nil }

// winExtendedPath 在路径接近 Windows MAX_PATH 限制时自动补全长路径前缀。
func winExtendedPath(path string) string {
	clean := filepath.Clean(path)
	if strings.HasPrefix(clean, `\\?\`) || len(clean) < 248 {
		return clean
	}
	if strings.HasPrefix(clean, `\\`) {
		return `\\?\UNC\` + clean[2:]
	}
	return `\\?\` + clean
}

// openScanFile 使用 FILE_FLAG_SEQUENTIAL_SCAN 标志打开只读文件，启用 Windows 缓存顺序预读。
func openScanFile(path string) (*os.File, error) {
	ptr, err := windows.UTF16PtrFromString(winExtendedPath(path))
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		ptr,
		windows.FILE_GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_SEQUENTIAL_SCAN,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

// findFirstFileEx 调用 FindFirstFileExW 并按信息级别 FindExInfoBasic + 大缓冲枚举目录项。
func findFirstFileEx(patternPtr *uint16, data *windows.Win32finddata, flags uint32) (windows.Handle, error) {
	r1, _, err := procFindFirstFileEx.Call(
		uintptr(unsafe.Pointer(patternPtr)),
		uintptr(findExInfoBasic),
		uintptr(unsafe.Pointer(data)),
		uintptr(findExSearchNameMatch),
		0,
		uintptr(flags),
	)
	handle := windows.Handle(r1)
	if handle == windows.InvalidHandle {
		return windows.InvalidHandle, err
	}
	return handle, nil
}

// winFindDirEntries 按文件系统物理顺序一次性批量读取目录项，省去 8.3 短名查询、排序与逐文件 Stat。
func winFindDirEntries(path string) ([]os.DirEntry, error) {
	pattern := winExtendedPath(filepath.Join(filepath.Clean(path), "*"))
	patternPtr, err := windows.UTF16PtrFromString(pattern)
	if err != nil {
		return nil, err
	}

	var data windows.Win32finddata
	handle, err := findFirstFileEx(patternPtr, &data, findFirstExLargeFetch)
	if handle == windows.InvalidHandle && errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		handle, err = findFirstFileEx(patternPtr, &data, 0)
	}
	if handle == windows.InvalidHandle {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return nil, nil
		}
		return nil, &os.PathError{Op: "readdir", Path: path, Err: err}
	}
	defer func() { _ = windows.FindClose(handle) }()

	entries := make([]os.DirEntry, 0, 32)
	for {
		name := windows.UTF16ToString(data.FileName[:])
		if name != "." && name != ".." {
			size := int64(data.FileSizeHigh)<<32 + int64(data.FileSizeLow)
			reparseTag := uint32(0)
			if data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
				reparseTag = data.Reserved0
			}
			entries = append(entries, &winScanDirEntry{
				name:       name,
				size:       size,
				modTime:    data.LastWriteTime.Nanoseconds(),
				attrs:      data.FileAttributes,
				reparseTag: reparseTag,
			})
		}
		if err := windows.FindNextFile(handle, &data); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return entries, &os.PathError{Op: "readdir", Path: path, Err: err}
		}
	}
	return entries, nil
}

// openScanDirectory 打开目录并按需跳过排序枚举全部子项（已有缓存切片时直接复用）。
func openScanDirectory(path string, cached []os.DirEntry) (scanDirectory, error) {
	entries := cached
	if entries == nil {
		var err error
		entries, err = winFindDirEntries(path)
		if err != nil {
			return nil, err
		}
	}
	return &winScanDirectory{path: path, entriesList: entries}, nil
}

func (d *winScanDirectory) entries() []os.DirEntry {
	return d.entriesList
}

func (d *winScanDirectory) entrySize(entry os.DirEntry) (int64, error) {
	if we, ok := entry.(*winScanDirEntry); ok {
		return we.size, nil
	}
	info, err := entry.Info()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (d *winScanDirectory) entryModTime(entry os.DirEntry) (int64, error) {
	if we, ok := entry.(*winScanDirEntry); ok {
		return we.modTime, nil
	}
	info, err := entry.Info()
	if err != nil {
		return 0, err
	}
	return info.ModTime().UnixNano(), nil
}

func (d *winScanDirectory) openEntry(entry os.DirEntry) (*os.File, error) {
	return openScanFile(filepath.Join(d.path, entry.Name()))
}

func (d *winScanDirectory) modTime() (int64, error) {
	info, err := os.Stat(d.path)
	if err != nil {
		return 0, err
	}
	return info.ModTime().UnixNano(), nil
}

func (d *winScanDirectory) close() {}

// scanWorkerCount 按 Windows 根目录磁盘介质返回适合 SSD 顺序扫描的并发 worker 数量。
func scanWorkerCount(roots []string) int {
	hasRemovableOrRemote := false
	for _, r := range roots {
		vol := filepath.VolumeName(filepath.Clean(r))
		if vol == "" {
			continue
		}
		ptr, err := windows.UTF16PtrFromString(vol + `\`)
		if err != nil {
			continue
		}
		dt := windows.GetDriveType(ptr)
		if dt == windows.DRIVE_REMOVABLE || dt == windows.DRIVE_REMOTE {
			hasRemovableOrRemote = true
			break
		}
	}
	if hasRemovableOrRemote {
		return 8
	}
	workers := runtime.NumCPU()
	if workers < 4 {
		return 4
	}
	if workers > 12 {
		return 12
	}
	return workers
}
