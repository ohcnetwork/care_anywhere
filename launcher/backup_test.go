package main

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
)

func TestBackupIsEncryptedToTheBackupKey(t *testing.T) {
	data := t.TempDir()
	id, _ := age.GenerateHybridIdentity()
	l := &launcher{data: data, secrets: secrets{BackupKey: id.String()}}
	os.MkdirAll(filepath.Join(data, "files", "bucket"), 0o700)
	os.WriteFile(filepath.Join(data, "files", "bucket", "scan.pdf"), []byte("patient scan"), 0o600)
	os.WriteFile(filepath.Join(data, "secrets.json"), []byte(`{"db_password":"x"}`), 0o600)
	dump := filepath.Join(data, "db.dump")
	os.WriteFile(dump, []byte("PGDMP"), 0o600)

	var out bytes.Buffer
	if err := l.writeEncryptedZip(&out, dump); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Bytes(), []byte("patient scan")) || bytes.Contains(out.Bytes(), []byte("PGDMP")) {
		t.Fatal("backup contains plain text")
	}

	other, _ := age.GenerateHybridIdentity()
	if _, err := age.Decrypt(bytes.NewReader(out.Bytes()), other); err == nil {
		t.Fatal("another key opened the backup")
	}
	r, err := age.Decrypt(bytes.NewReader(out.Bytes()), id)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range zr.File {
		got[f.Name] = true
	}
	for _, name := range []string{"database.dump", "secrets.json", "files/bucket/scan.pdf", "README.txt"} {
		if !got[name] {
			t.Errorf("backup is missing %s (has %v)", name, got)
		}
	}
}

func TestUnpackBackup(t *testing.T) {
	data := t.TempDir()
	id, _ := age.GenerateHybridIdentity()
	l := &launcher{data: data, secrets: secrets{BackupKey: id.String()}}
	os.MkdirAll(filepath.Join(data, "files", "bucket"), 0o700)
	os.WriteFile(filepath.Join(data, "files", "bucket", "scan.pdf"), []byte("patient scan"), 0o600)
	os.WriteFile(filepath.Join(data, "secrets.json"), []byte(`{"admin_password":"x"}`), 0o600)
	dump := filepath.Join(data, "db.dump")
	os.WriteFile(dump, []byte("PGDMP"), 0o600)
	var out bytes.Buffer
	if err := l.writeEncryptedZip(&out, dump); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "b.zip.age")
	os.WriteFile(backup, out.Bytes(), 0o600)

	other, _ := age.GenerateHybridIdentity()
	if err := unpackBackup(backup, other.String(), t.TempDir()); err == nil {
		t.Fatal("another key opened the backup")
	}
	if err := unpackBackup(backup, "not a key", t.TempDir()); err == nil {
		t.Fatal("a non-key was accepted")
	}
	dir := t.TempDir()
	if err := unpackBackup(backup, id.String(), dir); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "files", "bucket", "scan.pdf")); string(b) != "patient scan" {
		t.Fatalf("uploaded file not restored: %q", b)
	}

	// An unencrypted backup from an earlier version, with an entry that escapes the folder.
	plain := filepath.Join(t.TempDir(), "old.zip")
	f, _ := os.Create(plain)
	zw := zip.NewWriter(f)
	for _, name := range []string{"database.dump", "secrets.json", "../escape.txt", "files/../../escape2.txt"} {
		w, _ := zw.Create(name)
		w.Write([]byte("x"))
	}
	zw.Close()
	f.Close()
	parent := t.TempDir()
	dir = filepath.Join(parent, "restore")
	if err := unpackBackup(plain, "", dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"escape.txt", "escape2.txt"} {
		if _, err := os.Stat(filepath.Join(parent, name)); err == nil {
			t.Fatalf("%s was written outside the restore folder", name)
		}
	}
}
