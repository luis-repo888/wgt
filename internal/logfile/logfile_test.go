package logfile

import (
	"os"
	"path/filepath"
	"testing"
)

const testMaxBytes = 10

func readFile(t *testing.T, path string) string {
	t.Helper()

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	return string(content)
}

// openTestWriter 打开日志文件，并在测试结束时关闭。
func openTestWriter(t *testing.T, path string) *Writer {
	t.Helper()

	writer, err := Open(path, testMaxBytes)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}

	t.Cleanup(func() {
		if err := writer.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	return writer
}

func writeString(t *testing.T, writer *Writer, text string) {
	t.Helper()

	if _, err := writer.Write([]byte(text)); err != nil {
		t.Fatalf("Write(%q) error = %v", text, err)
	}
}

func TestWriterRotatesWhenFull(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "app.log")

	writer := openTestWriter(t, path)

	writeString(t, writer, "aaaa\n")
	writeString(t, writer, "bbbb\n")
	writeString(t, writer, "cccc\n")
	writeString(t, writer, "dddd\n")
	writeString(t, writer, "eeee\n")

	if got := readFile(t, path); got != "eeee\n" {
		t.Errorf("current file = %q, want %q", got, "eeee\n")
	}

	// 只保留一份旧文件：第二次轮转覆盖了第一次的 aaaa/bbbb。
	if got := readFile(t, path+BackupSuffix); got != "cccc\ndddd\n" {
		t.Errorf("backup file = %q, want %q", got, "cccc\ndddd\n")
	}
}

func TestWriterAppendsToExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	if err := os.WriteFile(path, []byte("old\n"), fileMode); err != nil {
		t.Fatal(err)
	}

	writer := openTestWriter(t, path)

	// 已有 4 字节，再写 8 字节超过上限，应先轮转。
	writeString(t, writer, "newline\n")

	if got := readFile(t, path+BackupSuffix); got != "old\n" {
		t.Errorf("backup file = %q, want %q", got, "old\n")
	}

	if got := readFile(t, path); got != "newline\n" {
		t.Errorf("current file = %q, want %q", got, "newline\n")
	}
}

func TestWriterKeepsOversizedRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")

	writer := openTestWriter(t, path)

	long := "this record is longer than the limit\n"
	writeString(t, writer, long)

	if got := readFile(t, path); got != long {
		t.Errorf("current file = %q, want %q", got, long)
	}

	if _, err := os.Stat(path + BackupSuffix); !os.IsNotExist(err) {
		t.Errorf("empty file should not be rotated, stat error = %v", err)
	}
}
