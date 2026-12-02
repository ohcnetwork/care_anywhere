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
