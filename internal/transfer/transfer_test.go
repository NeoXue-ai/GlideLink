package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestSanitizeRelPathRejectsTraversal(t *testing.T) {
	bad := []string{"", "../secret.txt", "a/../../etc/passwd", "/etc/passwd", `C:\Windows\win.ini`, `..\evil`}
	for _, p := range bad {
		if _, err := SanitizeRelPath(p); err == nil {
			t.Fatalf("expected error for unsafe path %q", p)
		}
	}
	good, err := SanitizeRelPath("project/sub/file.txt")
	if err != nil || good != filepath.Join("project", "sub", "file.txt") {
		t.Fatalf("unexpected sanitize result: %q err=%v", good, err)
	}
}

func TestNestedFolderAndMultiFileStreamingWithCollisionSafeRename(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	// Create single file + nested folder
	singleFile := filepath.Join(srcDir, "report.txt")
	if err := os.WriteFile(singleFile, []byte("hello glidelink report"), 0o644); err != nil {
		t.Fatal(err)
	}
	nestedDir := filepath.Join(srcDir, "myfolder")
	if err := os.MkdirAll(filepath.Join(nestedDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("0123456789abcdef"), 32*1024) // 512 KiB
	nestedFile := filepath.Join(nestedDir, "sub", "data.bin")
	if err := os.WriteFile(nestedFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	// Pre-populate collision file in dstDir to verify collision-safe rename
	if err := os.WriteFile(filepath.Join(dstDir, "report.txt"), []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}

	pt, err := PreparePaths([]string{singleFile, nestedDir})
	if err != nil {
		t.Fatalf("PreparePaths: %v", err)
	}

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- SendStream(context.Background(), pw, pt, nil)
		_ = pw.Close()
	}()

	tid, cnt, err := ReadStreamHeader(pr)
	if err != nil || tid != pt.TransferID {
		t.Fatalf("ReadStreamHeader: tid=%s err=%v", tid, err)
	}
	saved, err := ReceiveStreamBody(context.Background(), pr, tid, cnt, dstDir, nil)
	if err != nil {
		t.Fatalf("ReceiveStreamBody: %v", err)
	}
	if sendErr := <-errCh; sendErr != nil {
		t.Fatalf("SendStream: %v", sendErr)
	}
	if len(saved) != 2 {
		t.Fatalf("expected 2 top-level saved entries, got %v", saved)
	}
	// Original report.txt must be preserved untouched; incoming becomes "report (2).txt"
	orig, _ := os.ReadFile(filepath.Join(dstDir, "report.txt"))
	if string(orig) != "existing" {
		t.Fatalf("existing file was overwritten: %q", string(orig))
	}
	if filepath.Base(saved[0]) != "report (2).txt" {
		t.Fatalf("expected collision-safe name report (2).txt, got %s", saved[0])
	}
	// Verify byte-for-byte SHA256 of nested binary file
	gotBytes, err := os.ReadFile(filepath.Join(saved[1], "sub", "data.bin"))
	if err != nil {
		t.Fatalf("read received nested file: %v", err)
	}
	if sha256.Sum256(gotBytes) != sha256.Sum256(payload) {
		t.Fatal("SHA256 mismatch on received nested file")
	}
}
