// Package logfile 提供按大小轮转的日志文件。
// launchd 的 StandardErrorPath 由 launchd 打开并持有，newsyslog 改名后进程仍写旧文件，
// 所以由进程自己打开日志文件并负责轮转。
package logfile

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const (
	dirMode  = 0o755
	fileMode = 0o644

	// BackupSuffix 是轮转后旧文件的后缀，收集日志的调用方也用它；只保留一份，磁盘占用上限约为 2 × maxBytes。
	BackupSuffix = ".1"
)

// Writer 是并发安全的 io.Writer：写入后会超过 maxBytes 时，先把当前文件改名为 path.1 再新建。
type Writer struct {
	path     string
	maxBytes int64

	mu   sync.Mutex
	file *os.File
	size int64
}

// Open 以追加方式打开日志文件，目录不存在时创建。
func Open(path string, maxBytes int64) (*Writer, error) {
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return nil, err
	}

	writer := &Writer{path: path, maxBytes: maxBytes}
	if err := writer.openLocked(); err != nil {
		return nil, err
	}

	return writer, nil
}

// Write 实现 io.Writer。单条记录本身超过上限时照样写入，不截断。
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}

	n, err := w.file.Write(p)
	w.size += int64(n)

	return n, err
}

// Close 关闭当前日志文件。
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.file.Close()
}

func (w *Writer) openLocked() error {
	file, err := os.OpenFile(w.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, fileMode)
	if err != nil {
		return err
	}

	stat, err := file.Stat()
	if err != nil {
		file.Close()
		return err
	}

	w.file = file
	w.size = stat.Size()

	return nil
}

// rotateLocked 改名失败时仍重新打开原文件继续写：宁可超出上限也不丢日志，
// 失败原因写进日志本身，因为这里就是日志的出口，没有别处可报。
func (w *Writer) rotateLocked() error {
	w.file.Close()

	renameErr := os.Rename(w.path, w.path+BackupSuffix)

	if err := w.openLocked(); err != nil {
		return err
	}

	if renameErr != nil {
		n, _ := fmt.Fprintf(w.file, "logfile: rotate failed: %v\n", renameErr)
		w.size += int64(n)
	}

	return nil
}
