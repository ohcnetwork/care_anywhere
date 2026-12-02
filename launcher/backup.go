package main

import (
	"archive/zip"
	"errors"
	"filippo.io/age"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	backupEvery  = 24 * time.Hour
	backupsKept  = 14
	backupPrefix = "care-anywhere-backup-"
)

// restoreNotes is saved unencrypted next to the backups, and inside each one.
const restoreNotes = `CARE Anywhere backups
=====================

Each care-anywhere-backup-<date>.zip.age file is a ZIP encrypted with age (https://age-encryption.org)
to the backup key shown in CARE Anywhere's Settings (it starts with AGE-SECRET-KEY-). Without that
key the backups can't be opened, so keep a copy of it away from this computer.

To open one, save the key in a file, for example key.txt, and run the age tool:
  age -d -i key.txt -o backup.zip care-anywhere-backup-<date>.zip.age

The ZIP holds:
  database.dump  PostgreSQL custom-format dump of CARE's database (pg_dump -Fc)
  files/         Files uploaded to CARE
  secrets.json   Keys and passwords of the CARE Anywhere install it came from

To restore, use "Restore from a backup" in CARE Anywhere's Settings: it backs up the current
data first, then replaces it with the backup, on this or another computer.

To restore by hand instead, into a fresh CARE Anywhere data folder, stop CARE Anywhere, then:
  1. Copy files/ and secrets.json into the data folder.
  2. Start CARE Anywhere once so it creates the database, then stop it.
  3. Restore the database with the bundled tools (on Linux, pg_restore is in postgres/tools/bin),
     for example:
       postgres/bin/pg_ctl start -D <data>/postgres -o "-p 27102"
       postgres/bin/pg_restore --clean --if-exists -h 127.0.0.1 -p 27102 -U postgres -d postgres database.dump
       postgres/bin/pg_ctl stop -D <data>/postgres
`

// backupLoop backs up once a day while a backup folder is set and CARE is running.
func (l *launcher) backupLoop(gen int) {
	for gen == l.generation() && !l.isStopping() {
		st := l.getSettings()
		state, _ := l.svc("postgres").get()
		if st.BackupDir != "" && state == running && time.Since(st.LastBackup) >= backupEvery {
			_, _ = l.backup()
		}
		time.Sleep(time.Minute)
	}
}

// backup writes one ZIP with the database, uploaded files and keys to the backup folder.
func (l *launcher) backup() (string, error) {
	l.backupMu.Lock()
	defer l.backupMu.Unlock()
	dir := l.getSettings().BackupDir
	if dir == "" {
		return "", errors.New("choose a backup folder first")
	}
	path, err := l.writeBackup(dir)
	_ = l.updateSettings(func(s *settings) {
		if err != nil {
			s.LastBackupError = err.Error()
			return
		}
		s.LastBackup, s.LastBackupFile, s.LastBackupError = time.Now(), path, ""
	})
	if err != nil {
		log.Printf("backup failed: %v", err)
	} else {
		log.Printf("backup saved: %s", path)
	}
	return path, err
}

func (l *launcher) writeBackup(dir string) (string, error) {
	if err := checkWritable(dir); err != nil {
		return "", err
	}

	dump := filepath.Join(l.data, "backup.dump.tmp")
	defer os.Remove(dump)
	pgDump := l.pgTool("pg_dump")
	cmd := exec.Command(pgDump, "-Fc", "-h", "127.0.0.1",
		"-p", fmt.Sprint(l.port+2), "-U", "postgres", "-d", "postgres", "-f", dump)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+l.secrets.DBPassword)
	hideConsole(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("pg_dump: %v: %s", err, strings.TrimSpace(string(out)))
	}

	final := filepath.Join(dir, backupPrefix+time.Now().Format("2006-01-02-150405")+".zip.age")
	partial := final + ".partial"
	f, err := os.OpenFile(partial, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	if err := l.writeEncryptedZip(f, dump); err != nil {
		f.Close()
		os.Remove(partial)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(partial)
		return "", err
	}
	if err := os.Rename(partial, final); err != nil {
		return "", err
	}
	_ = os.WriteFile(filepath.Join(dir, "HOW-TO-RESTORE.txt"), []byte(restoreNotes), 0o644)
	pruneBackups(dir)
	return final, nil
}

// writeEncryptedZip writes the backup ZIP to w, encrypted to the backup key.
func (l *launcher) writeEncryptedZip(w io.Writer, dump string) error {
	id, err := age.ParseHybridIdentity(l.secrets.BackupKey)
	if err != nil {
		return fmt.Errorf("backup key: %w", err)
	}
	enc, err := age.Encrypt(w, id.Recipient())
	if err != nil {
		return err
	}
	zw := zip.NewWriter(enc)
	err = errors.Join(
		addFile(zw, dump, "database.dump"),
		addFile(zw, filepath.Join(l.data, "secrets.json"), "secrets.json"),
		addTree(zw, filepath.Join(l.data, "files"), "files"),
		addBytes(zw, "README.txt", []byte(restoreNotes)),
	)
	return errors.Join(err, zw.Close(), enc.Close())
}

func addBytes(zw *zip.Writer, name string, b []byte) error {
	w, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

func addFile(zw *zip.Writer, path, name string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, f)
	return err
}

func addTree(zw *zip.Writer, root, prefix string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		return addFile(zw, path, prefix+"/"+filepath.ToSlash(rel))
	})
}

// pruneBackups keeps the newest backupsKept backups made by CARE Anywhere in dir.
func pruneBackups(dir string) {
	matches, _ := filepath.Glob(filepath.Join(dir, backupPrefix+"*.zip"))
	encrypted, _ := filepath.Glob(filepath.Join(dir, backupPrefix+"*.zip.age"))
	matches = append(matches, encrypted...) // unencrypted ones are from older versions
	sort.Strings(matches)                   // names sort by date
	for len(matches) > backupsKept {
		os.Remove(matches[0])
		matches = matches[1:]
	}
}

func checkWritable(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("the backup folder must be a full path")
	}
	f, err := os.CreateTemp(dir, ".care-anywhere-write-test-*")
	if err != nil {
		return fmt.Errorf("can't write to %s: %w", dir, err)
	}
	f.Close()
	return os.Remove(f.Name())
}

// choosePath shows the OS's picker for a backup file, or for a folder to save backups in.
func choosePath(file bool) (string, error) {
	prompt, what := "Choose where to save CARE backups", "folder"
	if file {
		prompt, what = "Choose a CARE Anywhere backup to restore", "file"
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("osascript", "-e", `POSIX path of (choose `+what+` with prompt "`+prompt+`")`)
	case "windows":
		dialog := `$d = New-Object System.Windows.Forms.FolderBrowserDialog; $d.Description = '` + prompt + `'; ` +
			`if ($d.ShowDialog() -eq 'OK') { $d.SelectedPath }`
		if file {
			dialog = `$d = New-Object System.Windows.Forms.OpenFileDialog; $d.Title = '` + prompt + `'; ` +
				`$d.Filter = 'CARE Anywhere backups|*.zip.age;*.zip'; if ($d.ShowDialog() -eq 'OK') { $d.FileName }`
		}
		cmd = exec.Command("powershell", "-NoProfile", "-STA", "-Command",
			`Add-Type -AssemblyName System.Windows.Forms; `+dialog)
		hideConsole(cmd)
	default:
		if _, err := exec.LookPath("zenity"); err == nil {
			cmd = exec.Command("zenity", "--file-selection", "--title="+prompt)
			if !file {
				cmd.Args = append(cmd.Args, "--directory")
			}
		} else if _, err := exec.LookPath("kdialog"); err == nil {
			flag := "--getexistingdirectory"
			if file {
				flag = "--getopenfilename"
			}
			cmd = exec.Command("kdialog", flag, ".", "--title", prompt)
		} else {
			return "", errors.New("no file picker available: type the path instead")
		}
	}
	out, err := cmd.Output()
	path := strings.TrimSpace(string(out))
	if !file {
		path = strings.TrimRight(path, `/\`)
	}
	if err != nil || path == "" {
		return "", errors.New("nothing chosen")
	}
	return path, nil
}
