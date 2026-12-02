package main

import (
	"archive/zip"
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"filippo.io/age"
)

// restoreStatus is shown in the window while and after a restore runs.
type restoreStatus struct {
	Running bool   `json:"running"`
	Step    string `json:"step"`
	Error   string `json:"error"`
	Safety  string `json:"safety"` // backup of the data that was replaced
}

func (l *launcher) setRestore(change func(*restoreStatus)) {
	l.mu.Lock()
	change(&l.restoreSt)
	l.mu.Unlock()
}

func (l *launcher) restoreStatus() restoreStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.restoreSt
}

// startRestore replaces CARE's data with a backup, in the background.
func (l *launcher) startRestore(file, key string) error {
	l.mu.Lock()
	busy := l.restoreSt.Running || l.restarting || l.stopping
	if !busy {
		l.restoreSt = restoreStatus{Running: true, Step: "Opening the backup…"}
	}
	l.mu.Unlock()
	if busy {
		return errors.New("CARE Anywhere is busy; try again when it's ready")
	}
	go func() {
		safety, err := l.restore(file, key)
		l.setRestore(func(r *restoreStatus) {
			r.Running, r.Step, r.Safety = false, "", safety
			if err != nil {
				r.Error = err.Error()
			}
		})
		if err != nil {
			log.Printf("restore failed: %v", err)
		} else {
			log.Printf("restored %s; the replaced data is in %s", file, safety)
		}
	}()
	return nil
}

func (l *launcher) restore(file, key string) (string, error) {
	step := func(s string) { l.setRestore(func(r *restoreStatus) { r.Step = s }) }
	l.backupMu.Lock() // no daily backup in the middle
	defer l.backupMu.Unlock()

	stage := filepath.Join(l.data, "restore")
	os.RemoveAll(stage)
	defer os.RemoveAll(stage)
	if key == "" {
		key = l.secrets.BackupKey
	}
	if err := unpackBackup(file, key, stage); err != nil {
		return "", err
	}
	var restored secrets
	b, err := os.ReadFile(filepath.Join(stage, "secrets.json"))
	if err == nil {
		err = json.Unmarshal(b, &restored)
	}
	if err != nil || restored.AdminPassword == "" || restored.DjangoSecret == "" {
		return "", errors.New("this isn't a CARE Anywhere backup: its secrets.json is missing or damaged")
	}

	// Nothing is replaced unless the current data is safely backed up first.
	step("Backing up the current data first…")
	dir := l.getSettings().BackupDir
	if dir == "" {
		dir = filepath.Join(l.data, "backups")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
	}
	safety, err := l.writeBackup(dir)
	if err != nil {
		return "", fmt.Errorf("couldn't back up the current data, so nothing was changed: %w", err)
	}

	step("Restoring the backup (CARE restarts)…")
	var swapErr error
	if !l.restart(func() { swapErr = l.swapData(stage, restored) }) {
		return safety, errors.New("CARE Anywhere is busy; nothing was changed")
	}
	return safety, swapErr
}

// unpackBackup opens a backup (encrypted .zip.age, or a .zip from before encryption) into dir.
func unpackBackup(file, key, dir string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReader(f)
	var r io.Reader = br
	if head, _ := br.Peek(21); string(head) == "age-encryption.org/v1" {
		ids, err := age.ParseIdentities(strings.NewReader(key))
		if err != nil {
			return errors.New("that isn't a backup key (it starts with AGE-SECRET-KEY-)")
		}
		if r, err = age.Decrypt(br, ids...); err != nil {
			return errors.New("this backup key doesn't open this backup")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	zipPath := filepath.Join(dir, "backup.zip")
	out, err := os.OpenFile(zipPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, r)
	if err = errors.Join(err, out.Close()); err != nil {
		return fmt.Errorf("the backup is damaged: %w", err)
	}
	defer os.Remove(zipPath)

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return errors.New("this isn't a CARE Anywhere backup")
	}
	defer zr.Close()
	for _, zf := range zr.File {
		name := filepath.FromSlash(zf.Name)
		// Only what CARE Anywhere puts in a backup, and nothing outside dir.
		if !filepath.IsLocal(name) || strings.HasSuffix(zf.Name, "/") ||
			!(zf.Name == "database.dump" || zf.Name == "secrets.json" || strings.HasPrefix(zf.Name, "files/")) {
			continue
		}
		if err := extract(zf, filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("the backup is damaged: %w", err)
		}
	}
	for _, need := range []string{"database.dump", "secrets.json"} {
		if _, err := os.Stat(filepath.Join(dir, need)); err != nil {
			return fmt.Errorf("this isn't a CARE Anywhere backup: it has no %s", need)
		}
	}
	return nil
}

func extract(zf *zip.File, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	in, err := zf.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// swapData runs while CARE is stopped: it restores the database into a new database, and only
// when that worked swaps it in, with the backup's files and keys.
func (l *launcher) swapData(stage string, restored secrets) error {
	logTo := &service{Key: "restore"}
	pgDir := filepath.Join(l.data, "postgres")
	port := fmt.Sprint(l.port + 2)
	pw := "PGPASSWORD=" + l.secrets.DBPassword
	if err := l.runStep(logTo, nil, l.pgTool("pg_ctl"), "start", "-w", "-t", "120", "-D", pgDir,
		"-l", l.logPath("postgres-server"), "-o", "-p "+port); err != nil {
		return fmt.Errorf("starting the database: %w", err)
	}
	defer l.runStep(logTo, nil, l.pgTool("pg_ctl"), "stop", "-D", pgDir, "-m", "fast", "-w")

	// Each inner list runs as one transaction.
	sql := func(groups ...[]string) error {
		b, _ := json.Marshal(groups)
		return l.runStep(logTo, []string{pw, "PGPORT=" + port}, l.python, "-c", `import json, os, sys, psycopg
with psycopg.connect(host="127.0.0.1", port=int(os.environ["PGPORT"]), user="postgres",
                     password=os.environ["PGPASSWORD"], dbname="template1", autocommit=True) as c:
    for group in json.loads(sys.argv[1]):
        if len(group) == 1:
            c.execute(group[0])
        else:
            with c.transaction():
                for s in group:
                    c.execute(s)
`, string(b))
	}
	if err := sql([]string{"DROP DATABASE IF EXISTS care_restore"}, []string{"CREATE DATABASE care_restore"}); err != nil {
		return fmt.Errorf("preparing the database, nothing was changed: %w", err)
	}
	if err := l.runStep(logTo, []string{pw}, l.pgTool("pg_restore"), "--no-owner", "--exit-on-error",
		"-h", "127.0.0.1", "-p", port, "-U", "postgres", "-d", "care_restore",
		filepath.Join(stage, "database.dump")); err != nil {
		_ = sql([]string{"DROP DATABASE IF EXISTS care_restore"})
		return fmt.Errorf("the backup's database couldn't be restored, nothing was changed (see the restore log): %w", err)
	}
	if err := sql([]string{"DROP DATABASE IF EXISTS care_replaced"},
		[]string{"ALTER DATABASE postgres RENAME TO care_replaced", "ALTER DATABASE care_restore RENAME TO postgres"}); err != nil {
		return fmt.Errorf("switching to the restored database, nothing was changed: %w", err)
	}

	files := filepath.Join(l.data, "files")
	replaced := files + ".replaced"
	os.RemoveAll(replaced)
	if err := os.Rename(files, replaced); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the database was restored, but not the files: %w", err)
	}
	if err := os.Rename(filepath.Join(stage, "files"), files); errors.Is(err, os.ErrNotExist) {
		err = os.MkdirAll(files, 0o700)
	} else if err != nil {
		return fmt.Errorf("the database was restored, but not the files: %w", err)
	}

	// The backup's keys go with its data (the admin password, sign-in keys); the database
	// password belongs to this computer's database server.
	restored.DBPassword = l.secrets.DBPassword
	if restored.BackupKey == "" {
		restored.BackupKey = l.secrets.BackupKey
	}
	if restored.JWKS == "" {
		restored.JWKS = l.secrets.JWKS
	}
	b, _ := json.MarshalIndent(restored, "", "  ")
	if err := os.WriteFile(filepath.Join(l.data, "secrets.json"), b, 0o600); err != nil {
		return err
	}
	l.secrets = restored

	// The replaced data is in the safety backup.
	_ = sql([]string{"DROP DATABASE care_replaced WITH (FORCE)"})
	os.RemoveAll(replaced)
	return nil
}

const isWindows = runtime.GOOS == "windows"

// pgTool is a bundled PostgreSQL program. Linux bundles keep the client tools apart from the
// server (see scripts/build-bundle.sh).
func (l *launcher) pgTool(name string) string {
	if isWindows {
		name += ".exe"
	}
	path := filepath.Join(l.pgBin, name)
	if _, err := os.Stat(path); err != nil {
		return filepath.Join(l.pgBin, "..", "tools", "bin", name)
	}
	return path
}
