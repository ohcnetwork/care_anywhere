package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// settings are the choices the user makes on the dashboard, kept in the data folder.
type settings struct {
	// NetworkName makes CARE reachable at http://<name>.local:<port> on the local network.
	// Empty means this computer only.
	NetworkName string `json:"network_name"`
	BackupDir   string `json:"backup_dir"`

	LastBackup      time.Time `json:"last_backup"`
	LastBackupFile  string    `json:"last_backup_file"`
	LastBackupError string    `json:"last_backup_error"`
}

var labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// normalizeName turns "Clinic.local" into "clinic" and rejects names mDNS can't announce.
func normalizeName(name string) (string, error) {
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".local")
	if name == "" || labelRE.MatchString(name) {
		return name, nil
	}
	return "", errors.New("use letters, numbers and hyphens only, for example clinic or ward-3")
}

func (l *launcher) settingsPath() string { return filepath.Join(l.data, "settings.json") }

func (l *launcher) loadSettings() {
	if b, err := os.ReadFile(l.settingsPath()); err == nil {
		_ = json.Unmarshal(b, &l.settings)
	}
}

// saveSettings writes settings; callers hold l.mu or own l.settings.
func (l *launcher) saveSettings() error {
	b, _ := json.MarshalIndent(l.settings, "", "  ")
	tmp := l.settingsPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, l.settingsPath())
}

func (l *launcher) getSettings() settings {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.settings
}

func (l *launcher) updateSettings(change func(*settings)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	change(&l.settings)
	return l.saveSettings()
}
